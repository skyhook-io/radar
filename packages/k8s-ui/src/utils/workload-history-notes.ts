import { formatRelativeAgeTime } from './format'
import type { ReadGap, ReadKindRef } from '../types/read-coverage'
import { canonicalReadCode, gapReasonText, READ_ACTIONS, readActionFor } from './read-actions'

/**
 * Whether Radar holds every change since a workload existed, as Radar's
 * issuesapi.HistoryCoverage serializes it. Present only when incomplete;
 * when events were evicted, complete_since is sent only to callers who can
 * read every namespace.
 * An absent coverage value means complete history or an older Radar; it
 * does not establish completeness on its own.
 */
export interface WorkloadHistoryCoverage {
  incomplete: boolean
  complete_since?: string
  reasons: string[]
}

// Kinds a history gap names, as a reader knows them.
const KIND_LABELS: Record<string, string> = {
  'kueue.x-k8s.io/Workload': 'Kueue Workloads',
  'autoscaling.x-k8s.io/ProvisioningRequest': 'ProvisioningRequests',
}

function kindLabel(ref: ReadKindRef): string {
  return KIND_LABELS[`${ref.group ?? ''}/${ref.kind}`] ?? `${ref.kind} resources`
}

function joinWords(words: string[]): string {
  if (words.length <= 1) return words[0] ?? ''
  return `${words.slice(0, -1).join(', ')} and ${words[words.length - 1]}`
}

function gapClause(gap: ReadGap): string {
  const code = canonicalReadCode(gap.code)
  switch (code) {
    case 'radar_forbidden':
      return "Radar's Kubernetes identity may not list them"
    case 'radar_credentials_rejected':
      return "Kubernetes rejected Radar's credentials"
    case 'radar_kind_not_collected':
    case 'radar_namespace_not_collected':
      return "Radar doesn't collect them here"
  }
  if (typeof code === 'string' && Object.hasOwn(READ_ACTIONS, code)) {
    return readActionFor(code) === 'user_access'
      ? "you don't have access to list them in this namespace"
      : gapReasonText(code)
  }
  switch (gap.action) {
    case 'user_access':
      return "you don't have access to list them in this namespace"
    case 'radar_config':
      return "Radar's connection or collection settings need attention"
    case 'retry':
      return 'retry the read'
    case 'wait':
      return 'wait and retry the read'
    case 'check_target':
      return 'check the requested target and retry'
    case 'change_request':
      return 'change the read request'
    default:
      return gapReasonText(gap.code)
  }
}

/**
 * Sentences for a workload Timeline's note line: since when Radar's history
 * is complete, and which related kinds it can't include for this viewer.
 * When `options.boundaryInList` is true and `workloadHistoryBoundary(coverage)`
 * yields a dated boundary, the completeness sentence is omitted because the
 * caller renders that boundary inline as a list divider (undated incomplete
 * coverage still produces a sentence).
 * Unknown reasons and codes from a newer Radar still produce a sentence.
 */
export function workloadHistoryNotes(
  coverage?: WorkloadHistoryCoverage | null,
  gaps?: ReadGap[] | null,
  options?: { boundaryInList?: boolean },
): string[] {
  const notes: string[] = []
  // A dated boundary is drawn in the list instead (workloadHistoryBoundary).
  const listed = options?.boundaryInList && workloadHistoryBoundary(coverage) !== null
  if (coverage?.incomplete && !listed) {
    const why: string[] = []
    if (coverage.reasons.includes('observation_started_late')) why.push('recording started later')
    if (coverage.reasons.includes('events_evicted')) why.push('older history was deleted')
    const head = coverage.complete_since
      ? `Changes before ${formatRelativeAgeTime(coverage.complete_since)} may be missing`
      : 'Earlier changes may be missing'
    notes.push(why.length > 0 ? `${head}: ${joinWords(why)}.` : `${head}.`)
  }
  for (const gap of gaps ?? []) {
    const kinds = gap.kinds?.names?.map(kindLabel) ?? []
    const what = kinds.length > 0 ? `Changes to ${joinWords(kinds)}` : 'Some related changes'
    notes.push(`${what} aren't shown: ${gapClause(gap)}.`)
  }
  return notes
}

export interface WorkloadHistoryBoundary {
  atMs: number
  /** One muted line: where the held history begins. */
  label: string
  /** Why it begins there, and what would keep more. */
  tooltip: string
}

/** A short wall-clock time: HH:MM today, with the date on another day. */
export function formatBoundaryTime(ms: number, now = Date.now()): string {
  const at = new Date(ms)
  const time = at.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
  return at.toDateString() === new Date(now).toDateString()
    ? time
    : `${at.toLocaleDateString([], { month: 'short', day: 'numeric' })}, ${time}`
}

/**
 * Where a workload's held history begins, for a divider in its Timeline list.
 * Null when the history is complete or the server withheld the time.
 */
export function workloadHistoryBoundary(coverage?: WorkloadHistoryCoverage | null, now = Date.now()): WorkloadHistoryBoundary | null {
  if (!coverage?.incomplete || !coverage.complete_since) return null
  const atMs = Date.parse(coverage.complete_since)
  if (!Number.isFinite(atMs)) return null
  const late = coverage.reasons.includes('observation_started_late')
  const evicted = coverage.reasons.includes('events_evicted')
  const when = formatBoundaryTime(atMs, now)
  const label = late
    ? `Recording started at ${when} · earlier changes may be missing`
    : evicted
      ? `History before ${when} was deleted · earlier changes may be missing`
      : `History is complete from ${when} · earlier changes may be missing`
  const why = [
    late ? 'Radar keeps history in memory by default; configure SQLite or Postgres timeline storage to keep it across restarts.' : null,
    evicted ? 'Radar deleted older events to stay within its history size or retention limit.' : null,
  ].filter(Boolean).join(' ')
  return { atMs, label, tooltip: why || new Date(atMs).toLocaleString() }
}
