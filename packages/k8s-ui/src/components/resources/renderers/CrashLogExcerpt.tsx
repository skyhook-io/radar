import { clsx } from 'clsx'
import { FileText, RotateCcw } from 'lucide-react'
import type {
  ContainerCrashEvidence,
  ContainerCrashEvidenceOk,
  CrashLineSelection,
} from '../../../types'

// Generous margin over the server's 30-minute restart-loop hysteresis window so
// healthy pods that restarted days/weeks ago make zero HTTP requests while
// active/recent crashloops are always queried.
const RECENT_RESTART_WINDOW_MS = 35 * 60 * 1000

function isRecentTermination(finishedAt: string | undefined, nowMs: number): boolean {
  if (!finishedAt) return false
  const ts = Date.parse(finishedAt)
  if (!Number.isFinite(ts)) return false
  return nowMs - ts <= RECENT_RESTART_WINDOW_MS
}

function allMainContainersTerminated(pod: any): boolean {
  const mainSpecs: any[] = pod?.spec?.containers ?? []
  if (mainSpecs.length === 0) return false
  const mainStatuses: any[] = pod?.status?.containerStatuses ?? []
  return mainSpecs.every((c) => mainStatuses.some((s) => s.name === c.name && Boolean(s.state?.terminated)))
}

/**
 * Cheap client-side gate + stable cache-key fingerprint for Pod crash-evidence reads.
 *
 * Returns an empty string when the Pod is deleting, Succeeded, or has no
 * container with an active or recent (<35m) non-OOM failure (so healthy pods
 * with old restarts, pending pods, completed pods, and OOMKilled-only pods
 * make zero HTTP requests). Encodes Pod UID plus each eligible container's
 * target mode (current vs previous), restart count, and termination identity —
 * deliberately omitting transient Waiting/Running flips so CrashLoopBackOff ↔
 * Running ticks never clear and flash the card.
 */
export function podCrashEvidenceFingerprint(pod: any, nowMs = Date.now()): string {
  if (!pod || pod.metadata?.deletionTimestamp || pod.status?.phase === 'Succeeded') {
    return ''
  }
  const initSpecs: any[] = pod.spec?.initContainers ?? []
  const nativeSidecars = new Set(
    initSpecs.filter((c) => c?.restartPolicy === 'Always').map((c) => c.name as string),
  )
  const mainDone = allMainContainersTerminated(pod)
  const initStatuses: any[] = pod.status?.initContainerStatuses ?? []
  const mainStatuses: any[] = pod.status?.containerStatuses ?? []

  let hasCandidate = false
  const parts: string[] = [String(pod.metadata?.uid ?? '')]

  const visit = (cs: any, isInit: boolean) => {
    const term = cs?.state?.terminated
    const wait = cs?.state?.waiting
    const lastTerm = cs?.lastState?.terminated
    const restarts = cs?.restartCount ?? 0

    if (isInit && nativeSidecars.has(cs?.name) && term && mainDone) {
      return
    }

    let mode: 'c' | 'p' | null = null
    if (term) {
      const isExitZeroLoop =
        (!isInit || nativeSidecars.has(cs?.name)) &&
        restarts >= 3 &&
        isRecentTermination(term.finishedAt, nowMs)
      if (term.reason !== 'OOMKilled' && (term.exitCode !== 0 || term.reason === 'Error' || isExitZeroLoop)) {
        mode = 'c'
      }
    } else if (wait?.reason === 'CrashLoopBackOff') {
      if (lastTerm?.reason !== 'OOMKilled') {
        mode = 'p'
      }
    } else if (restarts > 0 && lastTerm && lastTerm.reason !== 'OOMKilled' && isRecentTermination(lastTerm.finishedAt, nowMs)) {
      mode = 'p'
    }

    if (mode) {
      hasCandidate = true
      const activeTerm = mode === 'c' ? term : lastTerm
      // Identify previous runs by termination containerID + finishedAt when
      // present (NOT restartCount) so Waiting(N) -> Running(N+1) keeps the
      // exact same cache key while lastState still describes run N.
      const runIdentity =
        mode === 'p' && (activeTerm?.containerID || activeTerm?.finishedAt)
          ? `${activeTerm?.containerID ?? ''}:${activeTerm?.finishedAt ?? ''}`
          : `${restarts}:${activeTerm?.containerID ?? ''}:${activeTerm?.finishedAt ?? ''}`
      parts.push(`${cs.name}:${mode}:${runIdentity}`)
    }
  }

  for (const cs of initStatuses) visit(cs, true)
  for (const cs of mainStatuses) visit(cs, false)

  return hasCandidate ? parts.join('|') : ''
}

/** Returns the names of Running containers with a recent (<35m) non-OOM
 *  restart (used to poll recovering containers until the settle window ends). */
export function podRecoveringCrashContainers(pod: any, nowMs = Date.now()): string[] {
  if (!pod || pod.metadata?.deletionTimestamp || pod.status?.phase === 'Succeeded') {
    return []
  }
  const allStatuses = [
    ...(pod.status?.initContainerStatuses ?? []),
    ...(pod.status?.containerStatuses ?? []),
  ]
  const names: string[] = []
  for (const cs of allStatuses) {
    if (!cs?.state?.running || (cs.restartCount ?? 0) <= 0) continue
    const lastTerm = cs.lastState?.terminated
    if (lastTerm && lastTerm.reason !== 'OOMKilled' && isRecentTermination(lastTerm.finishedAt, nowMs)) {
      names.push(cs.name)
    }
  }
  return names
}

/** True when a Pod currently has a Running container with a recent non-OOM
 *  restart (so an open drawer can re-check once the settle/loop window ages out). */
export function podHasRecoveringCrashCandidate(pod: any, nowMs = Date.now()): boolean {
  return podRecoveringCrashContainers(pod, nowMs).length > 0
}

/** Verifies that a returned entry matches the container run currently displayed. */
export function crashEvidenceMatchesContainerStatus(
  entry: ContainerCrashEvidence,
  status: any,
): boolean {
  if (!status) return false
  const displayedTerm =
    entry.logSource === 'current' ? status.state?.terminated : status.lastState?.terminated
  if (entry.logSource === 'current') {
    if (!displayedTerm) return false
    if (entry.restartCount !== (status.restartCount ?? 0)) return false
  } else if (!entry.finishedAt) {
    if (entry.restartCount !== (status.restartCount ?? 0)) return false
  }
  if (entry.finishedAt) {
    if (!displayedTerm?.finishedAt) return false
    const a = Date.parse(entry.finishedAt)
    const b = Date.parse(displayedTerm.finishedAt)
    if (!Number.isFinite(a) || !Number.isFinite(b) || Math.trunc(a / 1000) !== Math.trunc(b / 1000)) {
      return false
    }
  }
  return true
}

export function crashSelectionHeading(selection: CrashLineSelection, neutral = false): string {
  switch (selection) {
    case 'fatal_pattern':
      return neutral ? 'Log excerpt' : 'Crash log'
    case 'last_matched_line':
    case 'traceback_header_only':
      return 'Log excerpt'
    case 'log_tail':
      return 'Log tail'
    default:
      return 'Log excerpt'
  }
}

export function crashRunLabel(logSource: 'previous' | 'current'): string {
  return logSource === 'previous' ? 'previous run' : 'current run'
}

export function crashLogsActionLabel(logSource: 'previous' | 'current'): string {
  return logSource === 'previous' ? 'View previous logs' : 'View logs'
}

/** High- or medium-confidence evidence worth surfacing on compact Issues rows. */
export function isIssueDisplayableCrashEvidence(
  entry: ContainerCrashEvidence,
): entry is ContainerCrashEvidenceOk {
  return (
    entry.status === 'ok' &&
    (entry.logLineSelection === 'fatal_pattern' || entry.logLineSelection === 'last_matched_line')
  )
}

export interface CrashLogExcerptProps {
  entry: ContainerCrashEvidence
  /** True when the container is currently failing (CrashLoopBackOff or non-zero
   *  Terminated) — shows compact muted notes for empty/unavailable/too_large states. */
  activelyFailing?: boolean
  /** Use neutral "Log excerpt" heading and omit error border (e.g. exit-0 loops). */
  neutralHeading?: boolean
  canViewLogs?: boolean
  onOpenLogs?: (previous: boolean) => void
  onRetry?: () => void
  retrying?: boolean
}

export function CrashLogExcerpt({
  entry,
  activelyFailing = true,
  neutralHeading = false,
  canViewLogs = false,
  onOpenLogs,
  onRetry,
  retrying = false,
}: CrashLogExcerptProps) {
  const showOpenLogs = canViewLogs && Boolean(onOpenLogs)

  if (entry.status === 'ok') {
    const heading = crashSelectionHeading(entry.logLineSelection, neutralHeading)
    const run = crashRunLabel(entry.logSource)
    const accentBorder =
      entry.logLineSelection === 'fatal_pattern' && !neutralHeading
        ? 'border-l-2 border-l-semantic-error'
        : entry.logLineSelection === 'last_matched_line' && !neutralHeading
          ? 'border-l-2 border-l-semantic-warning'
          : ''

    return (
      <div
        className={clsx(
          'mt-2 rounded-md border border-theme-border bg-theme-surface px-2.5 py-2 text-xs',
          accentBorder,
        )}
        data-crash-evidence={entry.logLineSelection}
      >
        <div className="flex items-center justify-between gap-2 mb-1">
          <span className="text-[11px] font-medium text-theme-text-secondary">
            {heading} <span className="font-normal text-theme-text-tertiary">· {run}</span>
          </span>
          {showOpenLogs && (
            <button
              type="button"
              onClick={() => onOpenLogs!(entry.logSource === 'previous')}
              className="inline-flex items-center gap-1 shrink-0 text-[11px] font-medium text-accent-text hover:underline"
              data-crash-open-logs={entry.logSource}
            >
              <FileText className="w-3 h-3 shrink-0" aria-hidden />
              {crashLogsActionLabel(entry.logSource)}
            </button>
          )}
        </div>
        <pre className="m-0 whitespace-pre-wrap break-words font-mono text-[11px] leading-relaxed text-theme-text-primary">
          {entry.logLine}
        </pre>
      </div>
    )
  }

  if (entry.status === 'error') {
    return (
      <div className="mt-1.5 flex flex-wrap items-center gap-2 text-xs text-theme-text-tertiary" data-crash-evidence="error">
        <span>{"Couldn't read crash log."}</span>
        {onRetry && (
          <button
            type="button"
            onClick={onRetry}
            disabled={retrying}
            className="inline-flex items-center gap-1 font-medium text-accent-text hover:underline disabled:opacity-60"
          >
            <RotateCcw className="w-3 h-3" aria-hidden />
            Retry
          </button>
        )}
        {showOpenLogs && (
          <button
            type="button"
            onClick={() => onOpenLogs!(entry.logSource === 'previous')}
            className="font-medium text-accent-text hover:underline"
            data-crash-open-logs={entry.logSource}
          >
            {crashLogsActionLabel(entry.logSource)}
          </button>
        )}
      </div>
    )
  }

  if (!activelyFailing) return null

  if (entry.status === 'too_large') {
    const label = entry.logSource === 'previous' ? 'Previous log too large to preview.' : 'Log too large to preview.'
    return (
      <div className="mt-1.5 flex items-center gap-2 text-xs text-theme-text-tertiary" data-crash-evidence="too_large">
        <span>{label}</span>
        {showOpenLogs && (
          <button
            type="button"
            onClick={() => onOpenLogs!(entry.logSource === 'previous')}
            className="font-medium text-accent-text hover:underline"
            data-crash-open-logs={entry.logSource}
          >
            {crashLogsActionLabel(entry.logSource)}
          </button>
        )}
      </div>
    )
  }

  const runPrefix = entry.logSource === 'previous' ? 'Previous container log' : 'Container log'
  if (entry.status === 'empty') {
    return (
      <div className="mt-1.5 text-xs text-theme-text-tertiary" data-crash-evidence="empty">
        {runPrefix} was empty.
      </div>
    )
  }

  return (
    <div className="mt-1.5 flex flex-wrap items-center gap-2 text-xs text-theme-text-tertiary" data-crash-evidence="unavailable">
      <span>{runPrefix} is unavailable.</span>
      {onRetry && (
        <button
          type="button"
          onClick={onRetry}
          disabled={retrying}
          className="inline-flex items-center gap-1 font-medium text-accent-text hover:underline disabled:opacity-60"
        >
          <RotateCcw className="w-3 h-3" aria-hidden />
          Retry
        </button>
      )}
      {showOpenLogs && (
        <button
          type="button"
          onClick={() => onOpenLogs!(false)}
          className="font-medium text-accent-text hover:underline"
          data-crash-open-logs="current"
        >
          {entry.logSource === 'previous' ? 'View current logs' : 'View logs'}
        </button>
      )}
    </div>
  )
}
