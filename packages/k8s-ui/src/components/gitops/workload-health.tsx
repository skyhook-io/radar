import { Fragment } from 'react'
import { clsx } from 'clsx'
import type { HealthLevel } from '../resources/resource-utils'
import { Badge, type BadgeSeverity } from '../ui/Badge'
import { StatusDot, mapHealthToTone, worseTone, type StatusTone } from '../ui/status-tone'
import { healthToSeverity } from '../../utils/badge-colors'
import { formatCompactAge } from '../../utils/format'

export type GitOpsWorkloadHealthLevel = HealthLevel | 'progressing'
export type GitOpsWorkloadHealthCoverageStatus = 'complete' | 'partial'

export type GitOpsWorkloadHealthReason =
  | 'not_graded'
  | 'not_matched'
  | 'match_unverified'
  | 'user_forbidden'
  | 'pending'

/**
 * Host-supplied workload health rollup (e.g. from Radar Hub) attached to a
 * GitOps board row (`GitOpsRow.workloadHealth`) or managed cluster row
 * (`SveltosRegistrationRow.workloadHealth`).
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
  /** Optional verified offender link. */
  href?: string
  checked?: number
  notGraded?: number
  coverageStatus?: GitOpsWorkloadHealthCoverageStatus
  reason?: GitOpsWorkloadHealthReason
  observedAt?: string
}

export type GitOpsHealthFacetBucket = 'Healthy' | 'Progressing' | 'Degraded' | 'Unknown'

function isUngradedWorkloadHealth(level: GitOpsWorkloadHealthLevel, reason?: GitOpsWorkloadHealthReason): boolean {
  return level === 'unknown' && (reason === 'not_graded' || reason === 'not_matched')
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

export function isGitOpsWorkloadUnhealthy(health: GitOpsWorkloadHealth | undefined): boolean {
  return Boolean(health && gitOpsWorkloadHealthBucket(health.level, health.reason) === 'Degraded')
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

export function summarizeUnhealthyWorkloadHealth(values: readonly (GitOpsWorkloadHealth | undefined)[]): { count: number; tone: StatusTone } {
  let count = 0
  let tone: StatusTone = 'unknown'
  for (const health of values) {
    if (!health || !isGitOpsWorkloadUnhealthy(health)) continue
    count++
    tone = worseTone(tone, mapHealthToTone(health.level))
  }
  return { count, tone }
}

export function workloadHealthReasonLabel(reason: GitOpsWorkloadHealthReason | undefined): string | undefined {
  switch (reason) {
    case 'not_matched':
      return 'Not matched'
    case 'match_unverified':
      return 'Match not verified'
    case 'not_graded':
      return 'Only ungraded resource kinds'
    case 'user_forbidden':
      return 'Not visible to your account'
    case 'pending':
      return 'Refreshing workload health…'
    default:
      return undefined
  }
}

export function formatWorkloadHealthObservedLine(
  observedAt: string | undefined,
  now = Date.now(),
): string | undefined {
  const compact = formatCompactAge(observedAt, now)
  if (!compact) return undefined
  const age = compact === '0s' ? 'just now' : `${compact} ago`
  return `Last observed ${age}`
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

function breakAfterSlashes(text: string) {
  return text.split('/').map((part, index) => <Fragment key={index}>{index > 0 && <>/<wbr /></>}{part}</Fragment>)
}

export function WorkloadHealthCell({
  health,
  scopeNote,
  interactive = true,
  compact = false,
  hideDetail = false,
  detailClassName = 'text-[11px]',
  plainDetailToneClass = 'text-theme-text-tertiary',
}: {
  health: GitOpsWorkloadHealth
  scopeNote?: string
  interactive?: boolean
  compact?: boolean
  hideDetail?: boolean
  detailClassName?: string
  plainDetailToneClass?: string
}) {
  const ungraded = isUngradedWorkloadHealth(health.level, health.reason)
  const visual = workloadHealthBadgeVisual(health.level)

  const reasonLine = workloadHealthReasonLabel(health.reason)
  const pending = health.level === 'unknown' && health.reason === 'pending'
  const coverageLine = health.coverageStatus === 'partial' && !pending ? 'Incomplete workload coverage' : undefined
  const countsLine =
    health.checked != null && health.checked > 0 && health.notGraded != null && health.notGraded > 0
      ? `${health.checked} checked · ${health.notGraded} not graded`
      : undefined
  const observedLine = formatWorkloadHealthObservedLine(health.observedAt)

  const detailLayout = compact ? 'block truncate' : 'line-clamp-2 break-words'
  const supportingLine =
    health.detail ??
    reasonLine ??
    coverageLine ??
    countsLine ??
    observedLine

  const tooltipParts = new Set([
    ungraded ? undefined : health.label,
    countsLine,
    ungraded || pending ? health.detail : undefined,
    reasonLine,
    coverageLine,
    observedLine,
  ].filter((part): part is string => Boolean(part)))

  const title = ungraded || tooltipParts.size > 1 ? [...tooltipParts].join(' — ') : undefined
  const resolvedTitle = [title, scopeNote].filter(Boolean).join(' — ') || undefined

  const detailTitle = compact || !resolvedTitle ? supportingLine : [...new Set([supportingLine, ...tooltipParts, scopeNote])].filter(Boolean).join(' — ')

  if (ungraded || pending) {
    return <span className="text-xs text-theme-text-tertiary" title={resolvedTitle}>{pending ? 'Checking…' : health.reason === 'not_matched' ? 'Not matched' : '—'}</span>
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
          onClick={event => event.stopPropagation()}
          className="inline-flex hover:underline"
        >
          {badge}
        </a>
      ) : (
        <div>{badge}</div>
      )}
      {!hideDetail && supportingLine && (
        interactive && health.href && health.detail ? (
          <a
            href={health.href}
            title={detailTitle}
            onClick={event => event.stopPropagation()}
            className={clsx(detailLayout, 'text-accent-text hover:underline', detailClassName)}
          >
            {breakAfterSlashes(supportingLine)}
          </a>
        ) : (
          <div
            title={detailTitle}
            className={clsx(detailLayout, plainDetailToneClass, detailClassName)}
          >
            {breakAfterSlashes(supportingLine)}
          </div>
        )
      )}
    </div>
  )
}
