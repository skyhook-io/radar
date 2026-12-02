import { clsx } from 'clsx'
import { GitCommitHorizontal } from 'lucide-react'
import { buildCommitBrowseUrl, shortCommitSha } from '../../utils/git-provider-urls'
import { Tooltip } from '../ui/Tooltip'

/** How sure Radar is that this is the running code's own commit.
 *  - verified: a commit Radar verified; links to its page.
 *  - unverified: only a tag looks like a commit, or the commit and repository
 *    came from different sources; never linked.
 *  - suspect: the image may have inherited it from its base image; never linked. */
export type CommitPillVariant = 'verified' | 'unverified' | 'suspect'

export interface CommitPillProps {
  revision: string
  repository?: string
  variant?: CommitPillVariant
  /** Leave the pill unlinked even when its repository has a commit page. */
  noLink?: boolean
  /** A secondary container's commit: quieter text. */
  muted?: boolean
  className?: string
}

const BASE =
  'inline-flex max-w-full items-center gap-1 whitespace-nowrap rounded-full border bg-theme-surface py-px pl-1.5 pr-2 font-mono text-xs leading-4 no-underline'

/** One commit: an outline pill with the commit glyph and the short SHA. Unknown
 *  code is never a pill; callers keep their muted text for it. */
export function CommitPill({ revision, repository, variant = 'verified', noLink = false, muted = false, className }: CommitPillProps) {
  const short = shortCommitSha(revision) || revision
  const href = variant !== 'verified' || noLink ? null : buildCommitBrowseUrl(repository, revision)
  const title = variant === 'unverified'
    ? `${revision} (unverified)`
    : variant === 'suspect'
      ? `${revision} (may come from the base image)`
      : revision
  const classes = clsx(
    BASE,
    variant === 'unverified'
      ? 'border-dashed border-theme-border text-theme-text-secondary'
      : variant === 'suspect'
        ? 'border-dashed border-warning-text/50 text-theme-text-secondary'
        : clsx('border-theme-border', muted ? 'text-theme-text-secondary' : 'text-theme-text-primary'),
    href && 'transition-colors hover:border-accent hover:text-accent-text focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent',
    className,
  )
  const glyph = (
    <GitCommitHorizontal
      aria-hidden
      className={clsx('h-3 w-3 shrink-0', variant === 'suspect' ? 'text-warning-text' : 'text-theme-text-tertiary')}
    />
  )
  const body = (
    <>
      {glyph}
      <span>{short}</span>
      {variant === 'unverified' && (
        <>
          {' '}
          <span className="font-sans text-[10px] text-theme-text-tertiary">unverified</span>
        </>
      )}
    </>
  )
  if (href) {
    return (
      <a href={href} target="_blank" rel="noopener noreferrer" title={title} data-commit-pill={variant} className={classes}>
        {body}
      </a>
    )
  }
  const needsTip = short !== revision || variant !== 'verified'
  const node = (
    <span tabIndex={needsTip ? 0 : undefined} data-commit-pill={variant} className={clsx(classes, needsTip && 'focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent')}>
      {body}
    </span>
  )
  return needsTip ? <Tooltip content={title}>{node}</Tooltip> : node
}
