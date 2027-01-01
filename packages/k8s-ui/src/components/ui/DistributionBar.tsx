import { clsx } from 'clsx'
import { TRANSITION_BAR } from '../../utils/animation'

export interface DistributionSegment {
  key: string
  count: number
  /** Tailwind background class for this segment's fill (e.g. status-tone bg). */
  fillClass: string
}

// A single segmented proportion bar — the shared "distribution of statuses"
// element behind the Checks severity rollup, the Applications/GitOps health
// rollup, and the Issues rollup. One height, one track, one radius everywhere.
//
// Intentional empty state: with no data (sum === 0) it renders NOTHING rather
// than a flat grey track that reads as a skeleton/loading bar on sparse clusters.
export function DistributionBar({
  segments,
  className,
  ariaLabel = 'Distribution',
}: {
  segments: DistributionSegment[]
  className?: string
  ariaLabel?: string
}) {
  const sum = segments.reduce((n, s) => n + s.count, 0)
  if (sum === 0) return null
  return (
    <div
      className={clsx('flex h-1.5 overflow-hidden rounded-full bg-theme-elevated', className)}
      role="img"
      aria-label={ariaLabel}
    >
      {segments.map((s) =>
        s.count > 0 ? (
          <div
            key={s.key}
            className={clsx(s.fillClass, TRANSITION_BAR)}
            style={{ width: `${(s.count / sum) * 100}%` }}
          />
        ) : null,
      )}
    </div>
  )
}

// A legend entry for a DistributionBar: a tone dot + count + label. When onClick
// is provided it's a toggle (the legend doubles as the filter, as in the Checks
// and Issues queues); without it, it's a static legend item.
export function DistributionLegendChip({
  label,
  count,
  fillClass,
  textClass,
  active = false,
  onClick,
}: {
  label: string
  count: number
  fillClass: string
  /** Tone text class applied to the count when count > 0. */
  textClass?: string
  active?: boolean
  onClick?: () => void
}) {
  const inner = (
    <>
      <span className={clsx('h-2 w-2 rounded-full', fillClass, count === 0 && 'opacity-30')} />
      <span className={clsx('font-semibold tabular-nums', count > 0 ? textClass : 'text-theme-text-tertiary')}>{count}</span>
      <span>{label}</span>
    </>
  )
  if (!onClick) {
    return <span className="inline-flex items-center gap-1.5 px-2.5 py-1 text-xs text-theme-text-secondary">{inner}</span>
  }
  return (
    <button
      type="button"
      onClick={onClick}
      aria-pressed={active}
      className={clsx(
        // Bordered like FilterPill, so a clickable legend reads as filters.
        'group inline-flex items-center gap-1.5 rounded-md border px-2.5 py-1 text-xs transition-colors',
        'focus-visible:ring-2 focus-visible:ring-theme-text-primary/20 focus-visible:outline-none',
        active
          ? 'border-theme-text-primary/25 bg-theme-text-primary/10 text-theme-text-primary'
          : 'border-theme-border-light text-theme-text-secondary hover:border-theme-border hover:bg-theme-hover/50 hover:text-theme-text-primary',
      )}
    >
      {inner}
    </button>
  )
}
