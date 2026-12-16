import type { ReactNode } from 'react'
import { DetailTabStrip, type DetailShellTab } from '../shared/DetailShell'
import { Tooltip } from '../ui/Tooltip'

export interface GitOpsDetailCrumb {
  label: string
  onClick: () => void
  title: string
}

interface GitOpsDetailHeaderProps {
  onNavigateRoot: () => void
  parentCrumb?: GitOpsDetailCrumb
  title: string
  badges?: ReactNode
  toolLabel?: string
  kindLabel: string
  afterChip?: ReactNode
  freshness?: ReactNode
  facts?: ReactNode
  actions: ReactNode
  footer?: ReactNode
}

export function GitOpsDetailHeader({
  onNavigateRoot,
  parentCrumb,
  title,
  badges,
  toolLabel,
  kindLabel,
  afterChip,
  freshness,
  facts,
  actions,
  footer,
}: GitOpsDetailHeaderProps) {
  return (
    <div className="shrink-0 border-b border-theme-border bg-theme-base px-4 py-2.5">
      <div className="flex items-start justify-between gap-3">
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <button
            type="button"
            onClick={onNavigateRoot}
            className="shrink-0 text-xs font-medium text-sky-500 transition-colors hover:text-sky-400"
          >
            GitOps
          </button>
          <span className="shrink-0 text-xs text-theme-text-tertiary">/</span>
          {parentCrumb && (
            <>
              <button
                type="button"
                onClick={parentCrumb.onClick}
                className="shrink-0 truncate max-w-[200px] text-xs font-medium text-sky-500 transition-colors hover:text-sky-400"
                title={parentCrumb.title}
              >
                {parentCrumb.label}
              </button>
              <span className="shrink-0 text-xs text-theme-text-tertiary">/</span>
            </>
          )}
          <h1 className="min-w-0 truncate text-lg font-semibold text-theme-text-primary">
            {title}
          </h1>
          {badges}
          {toolLabel && (
            <span className="inline-flex shrink-0 items-center rounded border border-theme-border bg-theme-hover/50 px-1.5 py-0.5 text-[11px] font-medium text-theme-text-secondary">
              {toolLabel} · {kindLabel}
            </span>
          )}
          {afterChip}
        </div>
        {freshness && <div className="mt-1 shrink-0 text-[11px] text-theme-text-tertiary">{freshness}</div>}
      </div>
      <div className="mt-2 flex flex-wrap items-center justify-end gap-x-4 gap-y-1.5">
        {facts}
        <div className="ml-auto flex max-w-full flex-col items-end gap-1">
          {actions}
        </div>
      </div>
      {footer}
    </div>
  )
}

export function GitOpsDetailFact({ label, value }: { label: string; value: string }) {
  return (
    <span className="inline-flex min-w-0 max-w-full items-baseline gap-1">
      <span className="shrink-0 text-theme-text-tertiary">{label}:</span>
      <Tooltip content={value} delay={400} wrapperClassName="min-w-0">
        <span className="block truncate text-theme-text-primary">{value}</span>
      </Tooltip>
    </span>
  )
}

export type GitOpsDetailTabItem<T extends string> = Pick<DetailShellTab<T>, 'id' | 'label' | 'icon'>

interface GitOpsDetailTabBarProps<T extends string> {
  tabs: readonly GitOpsDetailTabItem<T>[]
  activeTab: T
  onTabChange: (tab: T) => void
  center?: ReactNode
  end?: ReactNode
}

export function GitOpsDetailTabBar<T extends string>({
  tabs,
  activeTab,
  onTabChange,
  center,
  end,
}: GitOpsDetailTabBarProps<T>) {
  return (
    <DetailTabStrip
      ariaLabel="GitOps detail view"
      tabs={tabs}
      activeTab={activeTab}
      onTabChange={onTabChange}
      center={center}
      end={end}
      wrapEnd
      className="shrink-0 gap-x-3 border-b border-theme-border bg-theme-base px-4"
    />
  )
}
