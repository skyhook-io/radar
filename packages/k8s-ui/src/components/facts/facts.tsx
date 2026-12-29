import type { ReactNode } from 'react'
import { clsx } from 'clsx'
import type { HealthLevel } from '../resources/resource-utils'
import { formatAge } from '../resources/resource-utils'
import { formatRelativeAgeTime } from '../../utils/format'
import { toneTextClass } from '../ui/status-tone'
import { Tooltip } from '../ui/Tooltip'

/**
 * One observed value and where it came from. A value the cluster does not
 * report is a fact too: its text says so and its tone is `unknown`, never a
 * zero or a calm default.
 */
export interface Fact {
  text: string
  tone: HealthLevel
  /** Where the value comes from, shown next to it so claims carry their source. */
  source?: string
  /** A timestamp the text refers to; the UI renders it as an age. */
  at?: string
  /** `since`: `at` is when a still-current state began, rendered "Failing for 2d" rather than "· 2d ago". */
  atMeaning?: 'since'
  /** The full explanation behind a short `source`, shown on hover only. */
  detail?: string
}

function formatFactUTC(at?: string): string | null {
  if (!at) return null
  const parsed = Date.parse(at)
  return Number.isFinite(parsed) ? new Date(parsed).toUTCString() : at
}

export function FactValue({ fact, className }: { fact: Fact; className?: string }) {
  const age = fact.at && fact.atMeaning === 'since' ? formatAge(fact.at) : null
  const when = fact.at && fact.atMeaning !== 'since' ? formatRelativeAgeTime(fact.at) : null
  const body = (
    <span className={clsx(toneTextClass(fact.tone), className)}>
      {fact.text}
      {age && <span className="text-theme-text-secondary"> for {age}</span>}
      {when && <span className="text-theme-text-secondary">{fact.text ? ' · ' : ''}{when}</span>}
    </span>
  )
  if (!fact.source && !fact.at && !fact.detail) return body
  const atLabel = formatFactUTC(fact.at)
  return (
    <Tooltip content={[atLabel ? `${fact.atMeaning === 'since' ? 'since ' : ''}${atLabel}` : null, fact.source, fact.detail].filter(Boolean).join(' · ')} position="top">
      {body}
    </Tooltip>
  )
}

export function FactSource({ fact, detailTooltip = false }: { fact: Fact; detailTooltip?: boolean }) {
  if (!fact.source) return null
  if (detailTooltip && fact.detail) {
    return (
      <div className="mt-0.5 text-[11.5px] text-theme-text-tertiary">
        <Tooltip content={fact.detail} position="top">
          <span
            tabIndex={0}
            aria-description={fact.detail}
            className="cursor-help rounded-sm focus-visible:text-theme-text-primary focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-accent"
          >
            {fact.source}
          </span>
        </Tooltip>
      </div>
    )
  }
  return <div className="mt-0.5 text-[11.5px] text-theme-text-tertiary">{fact.source}</div>
}

/** Label/value rows. Empty values stay visible: an unread value is shown as unread, not hidden. */
export function FactGrid({ children }: { children: ReactNode }) {
  return <dl className="grid grid-cols-[9.5rem_minmax(0,1fr)] items-baseline gap-x-4 gap-y-2 text-sm">{children}</dl>
}

export function FactRow({ label, children }: { label: ReactNode; children: ReactNode }) {
  return (
    <>
      <dt className="text-theme-text-tertiary">{label}</dt>
      <dd className="min-w-0 break-words text-theme-text-primary">{children}</dd>
    </>
  )
}
