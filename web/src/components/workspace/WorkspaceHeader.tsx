import type { ComponentType, ReactNode } from 'react'
import { PageArtFrame, type PageId } from '@skyhook-io/k8s-ui'

/**
 * The header every workspace screen starts with: the workspace's crumb
 * (“Velero /”), the screen title, and what the workspace puts under them.
 * The workspace's page drawing, when there is one, sits to the left of it all.
 */
export function WorkspaceHeader({
  page,
  icon: Icon,
  workspace,
  onWorkspace,
  title,
  actions,
  aside,
  children,
}: {
  page: PageId
  icon: ComponentType<{ className?: string }>
  /** The workspace's name in the crumb. */
  workspace: string
  /** Makes the crumb a link back to the workspace's first screen. */
  onWorkspace?: () => void
  title: string
  /** Sits at the end of the title line. */
  actions?: ReactNode
  /** Sits to the right of the whole header, aligned to its bottom; `children` then stay under the title on the left. */
  aside?: { content: ReactNode }
  /** Lines under the title: an intro, notes, pickers, filter chips. */
  children?: ReactNode
}) {
  const titleLine = (
    <div className="flex flex-wrap items-center gap-x-2">
      <nav aria-label="Location" className="flex items-center gap-1.5 text-sm text-theme-text-tertiary">
        <Icon className="h-3.5 w-3.5" />
        {onWorkspace ? (
          <button
            type="button"
            onClick={onWorkspace}
            className="hover:text-theme-text-primary hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent rounded"
          >
            {workspace}
          </button>
        ) : (
          workspace
        )}
        <span>/</span>
      </nav>
      <h1 className="text-lg font-semibold text-theme-text-primary">{title}</h1>
      {actions && <div className="ml-auto">{actions}</div>}
    </div>
  )
  return (
    <div className="px-5 pt-4 xl:px-7">
      <PageArtFrame page={page}>
        {aside ? (
          <div className="flex flex-wrap items-end justify-between gap-x-4 gap-y-2">
            <div className="min-w-0">
              {titleLine}
              {children}
            </div>
            {aside.content}
          </div>
        ) : (
          <>
            {titleLine}
            {children}
          </>
        )}
      </PageArtFrame>
    </div>
  )
}
