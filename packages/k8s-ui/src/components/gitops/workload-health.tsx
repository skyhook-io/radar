import type { MouseEvent as ReactMouseEvent } from 'react'
import { clsx } from 'clsx'
import type { HealthLevel } from '../resources/resource-utils'
import { Badge } from '../ui/Badge'
import { StatusDot, mapHealthToTone } from '../ui/status-tone'
import { healthToSeverity } from '../../utils/badge-colors'

/**
 * Host-supplied workload health rollup (e.g. from Radar Hub) attached to a
 * GitOps board row (`GitOpsRow.workloadHealth`) or managed cluster row
 * (`SveltosRegistrationOverview.workloadHealth`).
 *
 * Badges render from `level` through `mapHealthToTone` / `StatusDot` / `Badge`
 * so all six shared levels stay visually distinct (`unhealthy` red, `alert`
 * orange, `degraded` amber, `unknown` slate, `neutral` sky, `healthy` emerald).
 *
 * On the GitOps board, `level` maps into the existing Health facet and summary
 * buckets without altering Argo CD / Flux semantics:
 * - `'unhealthy' | 'alert' | 'degraded'` -> `'Degraded'` (workloads not healthy;
 *   drives the Degraded summary tile, Degraded facet, and red distribution segment)
 * - `'healthy'` -> `'Healthy'`
 * - `'neutral'` -> no bucket. Nothing was assessed (no workloads, all idle, or
 *   nothing applied), so it counts toward neither Healthy nor a problem; the
 *   cell still shows its label.
 * - `'unknown'` -> `'Unknown'`
 */
export interface GitOpsWorkloadHealth {
  level: HealthLevel
  label: string
  detail?: string
  title?: string
  href?: string
}

export type GitOpsHealthFacetBucket = 'Healthy' | 'Degraded' | 'Unknown'

export function gitOpsWorkloadHealthBucket(level: HealthLevel): GitOpsHealthFacetBucket | undefined {
  switch (mapHealthToTone(level)) {
    case 'neutral':
      return undefined
    case 'healthy':
      return 'Healthy'
    case 'unhealthy':
    case 'alert':
    case 'degraded':
      return 'Degraded'
    case 'unknown':
      return 'Unknown'
  }
}

export function workloadHealthSortRank(level: HealthLevel): number {
  switch (mapHealthToTone(level)) {
    case 'unhealthy':
      return 0
    case 'alert':
      return 1
    case 'degraded':
      return 2
    case 'unknown':
      return 3
    case 'neutral':
      return 4
    case 'healthy':
      return 5
  }
}

export function WorkloadHealthCell({
  health,
  interactive = true,
  onLinkClick,
  detailClassName = 'text-[11px]',
  plainDetailToneClass = 'text-theme-text-tertiary',
}: {
  health: GitOpsWorkloadHealth
  interactive?: boolean
  onLinkClick?: (event: ReactMouseEvent<HTMLAnchorElement>) => void
  detailClassName?: string
  plainDetailToneClass?: string
}) {
  const tone = mapHealthToTone(health.level)
  const severity = healthToSeverity(tone)
  const handleLinkClick = (event: ReactMouseEvent<HTMLAnchorElement>) => {
    event.stopPropagation()
    if (onLinkClick && !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey && event.button === 0) {
      onLinkClick(event)
    }
  }
  // Neutral means there is nothing to judge (nothing applied, no workloads), so
  // it reads as quiet text rather than a pill competing with real verdicts.
  const badge =
    tone === 'neutral' ? (
      <span className="text-xs text-theme-text-tertiary" title={health.title}>
        {health.label}
      </span>
    ) : (
      <Badge severity={severity} size="sm" title={health.title}>
        <StatusDot tone={tone} size="xs" />
        {health.label}
      </Badge>
    )
  return (
    <div className="min-w-0 space-y-0.5">
      {interactive && health.href && !health.detail ? (
        <a
          href={health.href}
          title={health.title ?? health.label}
          onClick={handleLinkClick}
          className="inline-flex hover:underline"
        >
          {badge}
        </a>
      ) : (
        <div>{badge}</div>
      )}
      {health.detail && (
        interactive && health.href ? (
          <a
            href={health.href}
            title={health.title ?? health.detail}
            onClick={handleLinkClick}
            className={clsx('block truncate text-accent-text hover:underline', detailClassName)}
          >
            {health.detail}
          </a>
        ) : (
          <div
            title={health.title ?? health.detail}
            className={clsx('truncate', plainDetailToneClass, detailClassName)}
          >
            {health.detail}
          </div>
        )
      )}
    </div>
  )
}
