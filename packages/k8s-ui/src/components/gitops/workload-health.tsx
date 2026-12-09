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

export type GitOpsWorkloadHealthReason =
  | 'spoke_unreachable'
  | 'not_graded'
  | 'user_forbidden'
  | 'unverified_attribution'
  | 'collector_unsynced'
  | 'helm_storage_denied'
  | 'pending'

/**
 * Host-supplied workload health rollup (e.g. from Radar Hub) attached to a
 * GitOps board row (`GitOpsRow.workloadHealth`) or managed cluster row
 * (`SveltosRegistrationOverview.workloadHealth`).
 *
 * Badges render from `level` through `mapHealthToTone` / `StatusDot` / `Badge`
 * so all shared levels stay visually distinct (`unhealthy` red, `alert` orange,
 * `degraded` amber, `progressing` blue, `unknown` slate, `neutral` quiet text,
 * `healthy` emerald).
 */
export interface GitOpsWorkloadHealth {
  level: GitOpsWorkloadHealthLevel
  label: string
  /** Optional supporting line under the badge (e.g. worst offender or short qualifier). */
  detail?: string
  /** Optional tooltip override; when omitted, built from counts, coverage, attribution, and observedAt. */
  title?: string
  /** Optional verified offender link. */
  href?: string
  checked?: number
  notGraded?: number
  notGradedKinds?: readonly string[]
  coverageStatus?: GitOpsWorkloadHealthCoverageStatus
  unverifiedAttribution?: boolean
  reason?: GitOpsWorkloadHealthReason
  observedAt?: string
  alignedWithApply?: GitOpsWorkloadHealthApplyAlignment
  now?: number
}

export type GitOpsHealthFacetBucket = 'Healthy' | 'Progressing' | 'Degraded' | 'Unknown'

function isUngradedWorkloadHealth(level: GitOpsWorkloadHealthLevel, reason?: GitOpsWorkloadHealthReason): boolean {
  return level === 'unknown' && reason === 'not_graded'
}

export function gitOpsWorkloadHealthBucket(level: GitOpsWorkloadHealthLevel, reason?: GitOpsWorkloadHealthReason): GitOpsHealthFacetBucket | undefined {
  if (isUngradedWorkloadHealth(level, reason)) return undefined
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

export function workloadHealthSortRank(level: GitOpsWorkloadHealthLevel, reason?: GitOpsWorkloadHealthReason): number {
  if (level === 'progressing' || isUngradedWorkloadHealth(level, reason)) return 4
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

export function workloadHealthReasonLabel(reason: GitOpsWorkloadHealthReason | undefined): string | undefined {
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

export function formatWorkloadHealthObservedLine(
  observedAt: string | undefined,
  alignedWithApply?: GitOpsWorkloadHealthApplyAlignment,
  now = Date.now(),
): string | undefined {
  const compact = formatCompactAge(observedAt, now)
  if (!compact) return undefined
  const age = compact === '0s' ? 'just now' : `${compact} ago`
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
  scopeNote,
  interactive = true,
  onLinkClick,
  detailClassName = 'text-[11px]',
  plainDetailToneClass = 'text-theme-text-tertiary',
}: {
  health: GitOpsWorkloadHealth
  scopeNote?: string
  interactive?: boolean
  onLinkClick?: (event: ReactMouseEvent<HTMLAnchorElement>) => void
  detailClassName?: string
  plainDetailToneClass?: string
}) {
  const ungraded = isUngradedWorkloadHealth(health.level, health.reason)
  const visual = workloadHealthBadgeVisual(health.level)
  const handleLinkClick = (event: ReactMouseEvent<HTMLAnchorElement>) => {
    event.stopPropagation()
    if (onLinkClick && !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey && event.button === 0) {
      onLinkClick(event)
    }
  }

  const unverifiedLine =
    health.unverifiedAttribution || health.reason === 'unverified_attribution'
      ? 'Current object health · attribution unverified'
      : undefined
  const reasonLine = health.reason && health.reason !== 'unverified_attribution'
    ? workloadHealthReasonLabel(health.reason)
    : undefined
  const coverageLine =
    health.coverageStatus === 'partial'
      ? 'Incomplete workload coverage'
      : health.coverageStatus === 'pending' && health.reason !== 'pending'
        ? 'Refreshing workload health…'
        : undefined
  const countsLine =
    health.checked != null && health.checked > 0 && health.notGraded != null && health.notGraded > 0
      ? `${health.checked} checked · ${health.notGraded} not graded`
      : undefined
  const observedLine = formatWorkloadHealthObservedLine(health.observedAt, health.alignedWithApply, health.now)
  const predatesApply = health.alignedWithApply === 'predatesApply'

  const supportingLine =
    health.detail ??
    unverifiedLine ??
    reasonLine ??
    coverageLine ??
    countsLine ??
    observedLine
  const showPredatesQualifier = predatesApply && !(supportingLine && supportingLine === observedLine)

  const tooltipParts = [
    ungraded ? undefined : health.label,
    countsLine,
    health.notGradedKinds?.length ? `Not graded: ${health.notGradedKinds.join(', ')}` : undefined,
    unverifiedLine,
    reasonLine,
    coverageLine,
    observedLine ?? (predatesApply ? 'May predate latest apply' : undefined),
  ].filter((part): part is string => Boolean(part))

  const defaultTitle = ungraded || tooltipParts.length > 1 ? tooltipParts.join(' — ') : undefined
  const title = health.title ?? defaultTitle
  const resolvedTitle = [title, scopeNote].filter(Boolean).join(' — ') || undefined

  if (ungraded) {
    return <span className="text-xs text-theme-text-tertiary" title={defaultTitle}>—</span>
  }

  // Neutral means there is nothing gradable (nothing applied, no workloads), so
  // it renders as quiet text rather than a pill competing with real verdicts.
  const badge = visual.quiet ? (
    <span className="text-xs text-theme-text-tertiary" title={resolvedTitle}>
      {health.label}
    </span>
  ) : (
    <Badge severity={visual.severity} size="sm" title={resolvedTitle}>
      <StatusDot tone={visual.tone} size="xs" />
      {health.label}
    </Badge>
  )

  return (
    <div className="min-w-0 space-y-0.5">
      {interactive && health.href && !supportingLine ? (
        <a
          href={health.href}
          title={resolvedTitle ?? health.label}
          onClick={handleLinkClick}
          className="inline-flex hover:underline"
        >
          {badge}
        </a>
      ) : (
        <div>{badge}</div>
      )}
      {supportingLine && (
        interactive && health.href && health.detail ? (
          <a
            href={health.href}
            title={resolvedTitle ?? supportingLine}
            onClick={handleLinkClick}
            className={clsx('block truncate text-accent-text hover:underline', detailClassName)}
          >
            {supportingLine}
          </a>
        ) : (
          <div
            title={resolvedTitle ?? supportingLine}
            className={clsx('truncate', plainDetailToneClass, detailClassName)}
          >
            {supportingLine}
          </div>
        )
      )}
      {showPredatesQualifier && (
        <div
          title={resolvedTitle ?? 'May predate latest apply'}
          className={clsx('truncate text-warning-text', detailClassName)}
        >
          May predate latest apply
        </div>
      )}
    </div>
  )
}
