import type { ComponentType, ReactNode } from 'react'
import { clsx } from 'clsx'
import { Link, type To } from 'react-router-dom'

/**
 * A top-level view's section strip: links between routes, underlined when
 * current. These are navigation links (aria-current), not an ARIA tab widget —
 * each section is its own URL, so they open in a new tab and survive reloads.
 * Callers own their destinations, including which query params carry over.
 */
export function NavTabs({ label, className, children }: { label: string; className?: string; children: ReactNode }) {
  return (
    <nav aria-label={label} className={clsx('flex items-center gap-1 border-b border-theme-border', className)}>
      {children}
    </nav>
  )
}

/** The props NavTab hands a custom link: anything that renders an anchor. */
export interface NavTabLinkProps {
  className: string
  'aria-current'?: 'page'
  children: ReactNode
}

type NavTabTarget = { to: To; link?: never } | { link: ComponentType<NavTabLinkProps>; to?: never }

export function NavTab({ active, children, ...target }: { active: boolean; children: ReactNode } & NavTabTarget) {
  const props: NavTabLinkProps = {
    className: clsx(
      'relative inline-flex items-center gap-1.5 px-3 py-2 text-sm font-medium transition-colors',
      active ? 'text-theme-text-primary' : 'text-theme-text-tertiary hover:text-theme-text-secondary',
    ),
    'aria-current': active ? 'page' : undefined,
    children: (
      <>
        {children}
        {active && <span aria-hidden className="absolute inset-x-2 bottom-0 h-0.5 rounded-full bg-accent" />}
      </>
    ),
  }
  if (target.link) {
    const Custom = target.link
    return <Custom {...props} />
  }
  return <Link to={target.to} {...props} />
}
