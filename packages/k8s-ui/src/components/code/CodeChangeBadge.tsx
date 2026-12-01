import { clsx } from 'clsx'
import { ExternalLink, GitCommitHorizontal } from 'lucide-react'
import { buildCommitCompareUrl, repoIdentity, type AppCodeSetter, type AppCodeSide } from '../../utils/app-code'
import { buildCommitBrowseUrl, shortCommitSha } from '../../utils/git-provider-urls'
import { CHIP, CHIP_TONE } from '../../utils/applications'
import { Tooltip } from '../ui/Tooltip'

export interface CodeChangeBadgeProps {
  /** The sides the workload ran before; empty when the container just started. */
  from: AppCodeSide[]
  /** Older sides the row recorded only as a count. */
  omittedFrom?: number
  to: AppCodeSide
  rolledBack?: boolean
  className?: string
}

// The badge clips its children to its rounded border, so an outside focus
// ring would be cut off; the ring sits inside each link instead.
const FOCUS = 'focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-accent'

function shortDigest(side: AppCodeSide): string | undefined {
  return side.digest?.split('@').pop()?.replace(/^sha256:/, '').slice(0, 12) || undefined
}

// A rebuilt side may name only its image; its tag is what a reader recognizes.
function imageTag(image: string | undefined): string | undefined {
  if (!image) return undefined
  const ref = image.split('@')[0]
  const colon = ref.lastIndexOf(':')
  return colon > ref.lastIndexOf('/') ? ref.slice(colon + 1) : undefined
}

/** The words a side shows, and whether they name a verified commit. */
export function codeSideText(side: AppCodeSide): { text: string; verified: boolean; title?: string } {
  if (side.revision) return { text: shortCommitSha(side.revision) || side.revision, verified: true, title: side.revision }
  if (side.unverified) {
    const short = shortCommitSha(side.unverified.value) || side.unverified.value
    return side.unverified.suspect === 'tag_only'
      ? { text: `tag ${short}`, verified: false, title: `Image tag ${side.unverified.value}, not a verified commit` }
      : { text: `${short}?`, verified: false, title: `${side.unverified.value}, not verified` }
  }
  const tag = imageTag(side.image)
  const digest = shortDigest(side)
  if (tag) return { text: tag, verified: false, title: side.image }
  if (digest) return { text: digest, verified: false, title: side.digest }
  return { text: side.image?.split('/').pop() ?? 'image', verified: false, title: side.image }
}

function Side({ side, role, disambiguate }: { side: AppCodeSide; role: 'from' | 'to'; disambiguate: boolean }) {
  const { text, verified, title } = codeSideText(side)
  const digest = disambiguate ? shortDigest(side) : undefined
  const label = digest && !text.includes(digest) ? `${text} · ${digest}` : text
  const href = verified ? buildCommitBrowseUrl(side.repository, side.revision) : null
  const tone = role === 'from'
    ? 'text-theme-text-tertiary line-through decoration-theme-text-tertiary/50'
    : verified
      ? 'font-semibold text-theme-text-primary'
      : 'text-theme-text-secondary'
  if (href) {
    return (
      <a href={href} target="_blank" rel="noopener noreferrer" title={title} className={clsx(tone, 'rounded-sm hover:text-accent-text hover:underline', FOCUS)}>
        {label}
      </a>
    )
  }
  return <span title={title} className={tone}>{label}</span>
}

/** Compare link between a single old commit and the new one in one repository. */
export function codeChangeCompareUrl(from: AppCodeSide[], to: AppCodeSide, omittedFrom = 0): string | undefined {
  // Older sides recorded only as a count could be other commits the
  // comparison would leave out.
  if (omittedFrom > 0) return undefined
  const single = from.length === 1 ? from[0] : undefined
  if (!single?.revision || !to.revision || !single.repository || !to.repository) return undefined
  if (repoIdentity(single.repository) !== repoIdentity(to.repository)) return undefined
  return buildCommitCompareUrl(to.repository, single.revision, to.revision)
}

/** One code change as a single bordered unit: the commit glyph, the old code
 *  (dimmed and struck), the new code, and Compare when both are full commits
 *  in one repository. */
export function CodeChangeBadge({ from, omittedFrom = 0, to, rolledBack = false, className }: CodeChangeBadgeProps) {
  const first = from[0]
  const more = Math.max(0, from.length - 1) + omittedFrom
  const compare = rolledBack ? undefined : codeChangeCompareUrl(from, to, omittedFrom)
  // A rebuild (same commit) or a re-pushed tag would read "x → x"; the digests
  // keep the change visible.
  const disambiguate = !!first && codeSideText(first).text === codeSideText(to).text
  const spoken = rolledBack
    ? `Code rolled back to ${codeSideText(to).text}`
    : first
      ? `Code changed from ${codeSideText(first).text}${more ? ` and ${more} more` : ''} to ${codeSideText(to).text}`
      : `Code started at ${codeSideText(to).text}`
  return (
    <span
      role="group"
      aria-label={spoken}
      data-code-change-badge=""
      className={clsx(
        'inline-flex max-w-full items-stretch overflow-hidden rounded-md border border-theme-border bg-theme-surface font-mono text-xs leading-5',
        className,
      )}
    >
      <span className="inline-flex items-center bg-accent-muted px-1.5 text-accent-text">
        <GitCommitHorizontal aria-hidden className="h-3.5 w-3.5" />
      </span>
      <span className="inline-flex min-w-0 flex-wrap items-center gap-x-1.5 px-2">
        {rolledBack ? (
          <>
            <span className="font-sans text-theme-text-tertiary">rolled back to</span>
            <Side side={to} role="to" disambiguate={false} />
          </>
        ) : (
          <>
            {first ? (
              <>
                <Side side={first} role="from" disambiguate={disambiguate} />
                {more > 0 && <span className="font-sans text-theme-text-tertiary">+{more}</span>}
                <span aria-hidden className="text-theme-text-tertiary">→</span>
              </>
            ) : (
              <span className="font-sans text-theme-text-tertiary">started</span>
            )}
            <Side side={to} role="to" disambiguate={disambiguate} />
          </>
        )}
      </span>
      {compare && (
        <a
          href={compare}
          target="_blank"
          rel="noopener noreferrer"
          className={clsx('inline-flex items-center gap-0.5 border-l border-theme-border px-2 font-sans text-accent-text hover:bg-theme-hover hover:underline', FOCUS)}
        >
          Compare
          <ExternalLink aria-hidden className="h-3 w-3" />
        </a>
      )}
    </span>
  )
}

/** A rebuilt row's time is only the earliest the change could have happened. */
export function ApproximateTimeMarker() {
  return (
    <Tooltip content="Rebuilt from ReplicaSet history: the change happened at this time or later.">
      <span data-time-approximate="" tabIndex={0} className="cursor-help text-xs text-theme-text-tertiary rounded focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent">
        time approximate
      </span>
    </Tooltip>
  )
}

const SETTER_NAME: Record<string, string> = { argocd: 'Argo CD', flux: 'Flux', helm: 'Helm' }

/** Who set the image the change runs. `gitops` marks a kubectl edit on an app
 *  a GitOps tool manages, where the edit didn't come from Git. */
export function CodeSetterNote({ setBy, gitops = false }: { setBy: AppCodeSetter; gitops?: boolean }) {
  if (setBy.by === 'kubectl') {
    return gitops ? (
      <span className={`${CHIP} ${CHIP_TONE.amber}`}>image set with kubectl, not from Git</span>
    ) : (
      <span className="text-xs text-theme-text-tertiary">image set with kubectl</span>
    )
  }
  return <span className="text-xs text-theme-text-tertiary">image set by {SETTER_NAME[setBy.by] ?? setBy.manager}</span>
}
