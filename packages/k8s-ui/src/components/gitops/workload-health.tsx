import type { MouseEvent as ReactMouseEvent } from 'react'
import { clsx } from 'clsx'
import type { HealthLevel } from '../resources/resource-utils'
import { Badge, type BadgeSeverity } from '../ui/Badge'
import { StatusDot, mapHealthToTone, type StatusTone } from '../ui/status-tone'
import { healthToSeverity } from '../../utils/badge-colors'
import { formatCompactAge } from '../../utils/format'

export type GitOpsWorkloadHealthLevel = HealthLevel | 'progressing'
export type GitOpsWorkloadHealthCoverageStatus = 'complete' | 'partial' | 'pending'
export type GitOpsWorkloadHealthApplyAlignment = 'unknown' | 'predatesApply'

export interface GitOpsWorkloadHealthUnverified {
  level: GitOpsWorkloadHealthLevel
  checked: number
  notHealthy?: number
  worstLabel?: string
}

/**
 * Host-supplied workload health rollup (e.g. from Radar Hub) attached to a
 * GitOps board row (`GitOpsRow.workloadHealth`) or managed cluster row
 * (`SveltosRegistrationOverview.workloadHealth`).
 *
 * Badges render from `level` through `mapHealthToTone` / `StatusDot` / `Badge`
 * so all shared levels stay visually distinct (`unhealthy` red, `alert` orange,
 * `degraded` amber, `progressing` blue, `unknown` slate, `neutral` quiet text,
 * `healthy` emerald).
 *
 * On the GitOps board, `level` maps into the existing Health facet and summary
 * buckets without altering Argo CD / Flux semantics:
 * - `'unhealthy' | 'alert' | 'degraded'` -> `'Degraded'`
 * - `'progressing'` -> `'Progressing'`
 * - `'healthy'` -> `'Healthy'`
 * - `'neutral'` -> no bucket (nothing assessed; quiet text in the cell)
 * - `'unknown'` -> `'Unknown'`
 */
export interface GitOpsWorkloadHealth {
  level: GitOpsWorkloadHealthLevel
  label: string
  detail?: string
  title?: string
  href?: string
  checked?: number
  notGraded?: number
  notGradedKinds?: readonly string[]
  coverageStatus?: GitOpsWorkloadHealthCoverageStatus
  coverageHint?: string
  unverifiedAttribution?: boolean
  unverifiedHealth?: GitOpsWorkloadHealthUnverified
  unknownReason?: string
  observedAt?: string
  alignedWithApply?: GitOpsWorkloadHealthApplyAlignment
  now?: number
}

export type GitOpsHealthFacetBucket = 'Healthy' | 'Progressing' | 'Degraded' | 'Unknown'

const CLOCK_SKEW_TOLERANCE_MS = 60_000

export function gitOpsWorkloadHealthBucket(level: GitOpsWorkloadHealthLevel): GitOpsHealthFacetBucket | undefined {
  if (level === 'progressing') return 'Progressing'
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

export function workloadHealthSortRank(level: GitOpsWorkloadHealthLevel): number {
  if (level === 'progressing') return 4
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

export function workloadHealthUnknownReasonLabel(reason: string | undefined): string | undefined {
  switch (reason) {
    case 'spoke_unreachable':
      return 'Spoke Radar agent offline'
    case 'not_graded':
      return 'Only ungraded resource kinds'
    case 'user_forbidden':
      return 'Not visible to your account'
    case 'unverified_attribution':
      return 'Current object health · attribution unverified'
    case 'collector_unsynced':
      return 'Spoke collector syncing'
    case 'helm_storage_denied':
      return 'Helm release storage read denied'
    case 'pending':
      return 'Refreshing workload health…'
    default:
      return undefined
  }
}

export function formatWorkloadHealthBadgeLabel(health: Pick<GitOpsWorkloadHealth, 'label' | 'checked' | 'notGraded'>): string {
  if (
    health.checked != null &&
    health.checked > 0 &&
    health.notGraded != null &&
    health.notGraded > 0 &&
    !health.label.includes('checked')
  ) {
    return `${health.label} · ${health.checked} checked · ${health.notGraded} not graded`
  }
  return health.label
}

export function formatWorkloadHealthObservedLine(
  observedAt: string | undefined,
  alignedWithApply?: GitOpsWorkloadHealthApplyAlignment,
  now = Date.now(),
): string | undefined {
  if (!observedAt) return undefined
  const parsed = Date.parse(observedAt)
  if (!Number.isFinite(parsed)) return undefined
  const diff = now - parsed
  let age: string | undefined
  if (diff < 0) {
    age = diff > -CLOCK_SKEW_TOLERANCE_MS ? 'just now' : undefined
  } else {
    const compact = formatCompactAge(observedAt, now)
    age = compact ? (compact === '0s' ? 'just now' : `${compact} ago`) : undefined
  }
  if (!age) return undefined
  return alignedWithApply === 'predatesApply'
    ? `Last observed ${age} · may predate latest apply`
    : `Last observed ${age}`
}

function workloadHealthBadgeVisual(level: GitOpsWorkloadHealthLevel): {
  quiet: boolean
  tone: StatusTone
  severity: BadgeSeverity
} {
  if (level === 'progressing') {
    return { quiet: false, tone: 'neutral', severity: 'info' }
  }
  const tone = mapHealthToTone(level)
  return {
    quiet: tone === 'neutral',
    tone,
    severity: healthToSeverity(tone),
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
  const visual = workloadHealthBadgeVisual(health.level)
  const badgeLabel = formatWorkloadHealthBadgeLabel(health)
  const handleLinkClick = (event: ReactMouseEvent<HTMLAnchorElement>) => {
    event.stopPropagation()
    if (onLinkClick && !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey && event.button === 0) {
      onLinkClick(event)
    }
  }

  const hints: string[] = []
  const pushHint = (line: string | undefined) => {
    if (!line) return
    if (health.detail && health.detail.includes(line)) return
    if (hints.includes(line)) return
    hints.push(line)
  }

  const hasUnverified = Boolean(
    health.unverifiedAttribution || health.unverifiedHealth || health.unknownReason === 'unverified_attribution',
  )
  if (hasUnverified) {
    const unverifiedLine = health.unverifiedHealth?.worstLabel
      ? `Current object health · attribution unverified · ${health.unverifiedHealth.worstLabel}`
      : 'Current object health · attribution unverified'
    pushHint(unverifiedLine)
  }

  if (health.unknownReason && health.unknownReason !== 'unverified_attribution') {
    pushHint(workloadHealthUnknownReasonLabel(health.unknownReason))
  }

  if (health.coverageHint) {
    pushHint(health.coverageHint)
  } else if (health.coverageStatus === 'partial') {
    pushHint('Incomplete workload coverage')
  } else if (health.coverageStatus === 'pending' && health.unknownReason !== 'pending') {
    pushHint('Refreshing workload health…')
  }

  const observedLine = formatWorkloadHealthObservedLine(health.observedAt, health.alignedWithApply, health.now)
  if (observedLine) {
    pushHint(observedLine)
  }

  const hasExtraTitleParts = Boolean(health.notGradedKinds?.length || hints.length > 0)
  const resolvedTitle =
    health.title ??
    (hasExtraTitleParts
      ? [
          badgeLabel,
          health.notGradedKinds?.length ? `Not graded: ${health.notGradedKinds.join(', ')}` : undefined,
          ...hints,
        ]
          .filter(Boolean)
          .join(' — ')
      : undefined)

  // Neutral means there is nothing to judge (nothing applied, no workloads), so
  // it reads as quiet text rather than a pill competing with real verdicts.
  const badge = visual.quiet ? (
    <span className="text-xs text-theme-text-tertiary" title={resolvedTitle}>
      {badgeLabel}
    </span>
  ) : (
    <Badge severity={visual.severity} size="sm" title={resolvedTitle}>
      <StatusDot tone={visual.tone} size="xs" />
      {badgeLabel}
    </Badge>
  )
  return (
    <div className="min-w-0 space-y-0.5">
      {interactive && health.href && !health.detail ? (
        <a
          href={health.href}
          title={resolvedTitle ?? badgeLabel}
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
            title={resolvedTitle ?? health.detail}
            onClick={handleLinkClick}
            className={clsx('block truncate text-accent-text hover:underline', detailClassName)}
          >
            {health.detail}
          </a>
        ) : (
          <div
            title={resolvedTitle ?? health.detail}
            className={clsx('truncate', plainDetailToneClass, detailClassName)}
          >
            {health.detail}
          </div>
        )
      )}
      {hints.map(hint => (
        <div
          key={hint}
          title={resolvedTitle ?? hint}
          className={clsx('truncate', plainDetailToneClass, detailClassName)}
        >
          {hint}
        </div>
      ))}
    </div>
  )
}
