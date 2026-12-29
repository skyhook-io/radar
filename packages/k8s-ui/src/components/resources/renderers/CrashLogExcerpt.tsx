import { clsx } from 'clsx'
import { FileText, RotateCcw } from 'lucide-react'
import type {
  ContainerCrashEvidence,
  ContainerCrashEvidenceOk,
  CrashLineSelection,
} from '../../../types'

/**
 * Cheap client-side gate + cache-key fingerprint for Pod crash-evidence reads.
 *
 * Returns an empty string when the Pod is deleting, Succeeded, or has no
 * container with non-OOM failure / restart history (so healthy, pending,
 * completed, and OOMKilled-only Pods make zero HTTP requests). Otherwise
 * encodes Pod UID plus each container's restart count and termination identity
 * so React Query refetches automatically after a new crash. The server applies
 * the authoritative active-crash / settle-window eligibility rules.
 */
export function podCrashEvidenceFingerprint(pod: any): string {
  if (!pod || pod.metadata?.deletionTimestamp || pod.status?.phase === 'Succeeded') {
    return ''
  }
  const initStatuses: any[] = pod.status?.initContainerStatuses ?? []
  const mainStatuses: any[] = pod.status?.containerStatuses ?? []
  const allStatuses = [...initStatuses, ...mainStatuses]
  if (allStatuses.length === 0) return ''

  let hasCandidate = false
  const parts: string[] = [String(pod.metadata?.uid ?? '')]

  for (const cs of allStatuses) {
    const term = cs?.state?.terminated
    const wait = cs?.state?.waiting
    const lastTerm = cs?.lastState?.terminated
    const restarts = cs?.restartCount ?? 0

    let candidate = false
    if (term) {
      if (term.reason !== 'OOMKilled' && (term.exitCode !== 0 || term.reason === 'Error' || restarts > 0)) {
        candidate = true
      }
    } else if (wait?.reason === 'CrashLoopBackOff') {
      if (lastTerm?.reason !== 'OOMKilled') {
        candidate = true
      }
    } else if (restarts > 0 && lastTerm && lastTerm.reason !== 'OOMKilled') {
      candidate = true
    }

    if (candidate) {
      hasCandidate = true
      parts.push(
        `${cs.name}:${restarts}:${term ? `t/${term.exitCode ?? ''}/${term.containerID ?? ''}/${term.finishedAt ?? ''}` : wait?.reason ?? 'r'}:${lastTerm ? `l/${lastTerm.exitCode ?? ''}/${lastTerm.containerID ?? ''}/${lastTerm.finishedAt ?? ''}` : ''}`,
      )
    }
  }

  return hasCandidate ? parts.join('|') : ''
}

export function crashSelectionHeading(selection: CrashLineSelection, neutral = false): string {
  switch (selection) {
    case 'fatal_pattern':
      return neutral ? 'Log excerpt' : 'Crash log'
    case 'last_matched_line':
      return 'Matched log line'
    case 'traceback_header_only':
      return 'Traceback header'
    case 'log_tail':
      return 'Log tail'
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
   *  Terminated) — shows compact muted notes for empty/unavailable states. */
  activelyFailing?: boolean
  /** Use neutral "Log excerpt" heading for fatal_pattern (e.g. probe kills). */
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
      entry.logLineSelection === 'fatal_pattern'
        ? 'border-l-2 border-l-red-500/70'
        : entry.logLineSelection === 'last_matched_line'
          ? 'border-l-2 border-l-amber-500/70'
          : ''

    return (
      <div
        className={clsx(
          'mt-2 rounded-md border border-theme-border bg-theme-well px-2.5 py-2 text-xs',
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
      <div className="mt-1.5 flex items-center gap-2 text-xs text-theme-text-tertiary" data-crash-evidence="error">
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
      </div>
    )
  }

  if (!activelyFailing) return null

  const runPrefix = entry.logSource === 'previous' ? 'Previous container log' : 'Container log'
  if (entry.status === 'empty') {
    return (
      <div className="mt-1.5 text-xs text-theme-text-tertiary" data-crash-evidence="empty">
        {runPrefix} was empty.
      </div>
    )
  }

  return (
    <div className="mt-1.5 flex items-center gap-2 text-xs text-theme-text-tertiary" data-crash-evidence="unavailable">
      <span>{runPrefix} is unavailable.</span>
      {showOpenLogs && (
        <button
          type="button"
          onClick={() => onOpenLogs!(false)}
          className="font-medium text-accent-text hover:underline"
        >
          View logs
        </button>
      )}
    </div>
  )
}
