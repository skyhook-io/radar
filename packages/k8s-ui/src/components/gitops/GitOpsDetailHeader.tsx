import { Fragment, type ComponentType, type ReactNode } from 'react'
import { clsx } from 'clsx'
import { Tooltip } from '../ui/Tooltip'

export interface GitOpsDetailCrumb {
  label: string
  onClick: () => void
  title?: string
}

export interface GitOpsDetailHeaderProps {
  rootLabel?: string
  onNavigateRoot: () => void
  breadcrumbs?: readonly GitOpsDetailCrumb[]
  title: ReactNode
  badges?: ReactNode
  toolLabel?: string
  kindLabel?: string
  afterChip?: ReactNode
  freshness?: ReactNode
  facts?: ReactNode
  actions?: ReactNode
  footer?: ReactNode
  className?: string
}

export function GitOpsDetailHeader({
  rootLabel = 'GitOps',
  onNavigateRoot,
  breadcrumbs,
  title,
  badges,
  toolLabel,
  kindLabel,
  afterChip,
  freshness,
  facts,
  actions,
  footer,
  className,
}: GitOpsDetailHeaderProps) {
  return (
    <header className={clsx('shrink-0 border-b border-theme-border bg-theme-base px-4 py-2.5', className)}>
      <div className="flex items-start justify-between gap-3">
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <button
            type="button"
            onClick={onNavigateRoot}
            className="shrink-0 text-xs font-medium text-sky-500 transition-colors hover:text-sky-400"
          >
            {rootLabel}
          </button>
          <span className="shrink-0 text-xs text-theme-text-tertiary">/</span>
          {breadcrumbs?.map((crumb, index) => (
            <Fragment key={`${crumb.label}-${index}`}>
              <button
                type="button"
                onClick={crumb.onClick}
                className="shrink-0 max-w-[200px] truncate text-xs font-medium text-sky-500 transition-colors hover:text-sky-400"
                title={crumb.title}
              >
                {crumb.label}
              </button>
              <span className="shrink-0 text-xs text-theme-text-tertiary">/</span>
            </Fragment>
          ))}
          <h1 className="min-w-0 truncate text-lg font-semibold text-theme-text-primary">
            {title}
          </h1>
          {badges}
          {toolLabel && (
            <span className="inline-flex shrink-0 items-center rounded border border-theme-border bg-theme-hover/50 px-1.5 py-0.5 text-[11px] font-medium text-theme-text-secondary">
              {kindLabel ? `${toolLabel} · ${kindLabel}` : toolLabel}
            </span>
          )}
          {afterChip}
        </div>
        {freshness && (
          <div className="mt-1 shrink-0 text-[11px] text-theme-text-tertiary">
            {freshness}
          </div>
        )}
      </div>
      {(facts || actions) && (
        <div className="mt-2 flex flex-wrap items-center justify-end gap-x-4 gap-y-1.5">
          {facts}
          {actions && (
            <div className="ml-auto flex max-w-full flex-col items-end gap-1">
              {actions}
            </div>
          )}
        </div>
      )}
      {footer}
    </header>
  )
}

export function GitOpsDetailFact({
  label,
  value,
  tooltip,
  className,
}: {
  label: string
  value: ReactNode
  tooltip?: string
  className?: string
}) {
  const tip = tooltip ?? (typeof value === 'string' ? value : undefined)
  return (
    <span className={clsx('inline-flex min-w-0 max-w-full items-baseline gap-1', className)}>
      <span className="shrink-0 text-theme-text-tertiary">{label}:</span>
      {tip ? (
        <Tooltip content={tip} delay={400} wrapperClassName="min-w-0">
          <span className="block truncate text-theme-text-primary">{value}</span>
        </Tooltip>
      ) : (
        <span className="min-w-0 text-theme-text-primary">{value}</span>
      )}
    </span>
  )
}

export interface GitOpsDetailTabItem<T extends string = string> {
  id: T
  label: string
  icon?: ComponentType<{ className?: string }>
  count?: number | string
}

export interface GitOpsDetailTabBarProps<T extends string = string> {
  tabs: readonly GitOpsDetailTabItem<T>[]
  activeTab: T
  onTabChange: (tab: T) => void
  ariaLabel?: string
  center?: ReactNode
  right?: ReactNode
  className?: string
}

export function GitOpsDetailTabBar<T extends string = string>({
  tabs,
  activeTab,
  onTabChange,
  ariaLabel,
  center,
  right,
  className,
}: GitOpsDetailTabBarProps<T>) {
  return (
    <div className={clsx('flex shrink-0 flex-wrap items-center justify-between gap-3 border-b border-theme-border bg-theme-base px-4 py-2', className)}>
      <nav aria-label={ariaLabel} className="flex items-center gap-1 rounded-md border border-theme-border bg-theme-surface p-1">
        {tabs.map(tab => {
          const active = tab.id === activeTab
          const Icon = tab.icon
          return (
            <button
              key={tab.id}
              type="button"
              aria-pressed={active}
              onClick={() => onTabChange(tab.id)}
              className={clsx(
                'inline-flex items-center gap-1.5 rounded px-2.5 py-1 text-xs font-medium transition-colors',
                active
                  ? 'bg-skyhook-500 text-white'
                  : 'text-theme-text-secondary hover:bg-theme-hover hover:text-theme-text-primary',
              )}
            >
              {Icon && <Icon className="h-3.5 w-3.5" aria-hidden />}
              <span>{tab.label}</span>
              {tab.count !== undefined && (
                <span
                  className={clsx(
                    'rounded px-1.5 text-[11px] tabular-nums',
                    active ? 'bg-white/20 text-white' : 'bg-theme-elevated text-theme-text-tertiary',
                  )}
                >
                  {tab.count}
                </span>
              )}
            </button>
          )
        })}
      </nav>
      {center}
      {right && (
        <div className="flex min-w-0 flex-wrap items-center justify-end gap-2">
          {right}
        </div>
      )}
    </div>
  )
}
