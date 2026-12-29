import { useEffect, useRef } from 'react'
import type { GitOpsSyncWindowSummary } from '../../types/gitops-insights'

const MAX_CHUNK_MS = 6 * 60 * 60 * 1000
const BOUNDARY_SLACK_MS = 1500
const FAST_RETRY_MS = 15 * 1000
const MAX_FAST_RETRIES = 3
const SLOW_RETRY_MS = 60 * 1000

export interface UseSyncWindowRefreshOptions {
  /**
   * Stable identity of the viewed Application (e.g. context + kind + namespace + name).
   * Changing `appKey` resets any active timers and retry budgets cleanly so one
   * app never inherits another app's exhausted retry state.
   */
  appKey: string
  syncWindow?: GitOpsSyncWindowSummary | null
  /**
   * Optional independent refresh hint (e.g. `summary.syncWindowRecheckAt`) used
   * when `syncWindow` is absent because policy is currently indeterminate but a
   * readable AppProject defines a future full-deny start.
   */
  recheckAt?: string | null
  /**
   * Refetch callback (e.g. React Query's `insightsQ.refetch`). Invoked with
   * `{ cancelRefetch: false }` so an in-flight user or SSE poll is not aborted.
   */
  refetch: (options?: { cancelRefetch?: boolean }) => Promise<unknown> | unknown
}

function isTerminalHttpError(err: unknown): boolean {
  if (!err || typeof err !== 'object') return false
  const status = (err as { status?: unknown; response?: { status?: unknown } }).status
    ?? (err as { response?: { status?: unknown } }).response?.status
  return status === 403 || status === 404
}

function extractRefetchError(result: unknown): unknown {
  if (!result || typeof result !== 'object') return undefined
  if ('error' in result) return (result as { error?: unknown }).error
  return undefined
}

/**
 * Re-evaluates GitOps insights across an AppProject sync-window boundary even
 * when no Kubernetes object changes in the cluster.
 *
 * - Chunks multi-day waits in 6h increments to stay well below 32-bit timer caps.
 * - Uses bounded fast retries (3 × 15s) followed by visible-tab 60s catch-up
 *   retries if client clock skew or a transient error leaves the deadline
 *   overdue, stopping on terminal 403/404 responses or unmount.
 * - Immediately reconciles overdue boundaries when the tab returns from sleep
 *   or reconnects (`visibilitychange`, `pageshow`, `online`).
 */
export function useSyncWindowRefresh({ appKey, syncWindow, recheckAt, refetch }: UseSyncWindowRefreshOptions): void {
  const wakeAt = syncWindow?.nextChange || syncWindow?.recheckAt || recheckAt || undefined
  const refetchRef = useRef(refetch)
  refetchRef.current = refetch

  useEffect(() => {
    if (!wakeAt) return
    const targetMs = Date.parse(wakeAt)
    if (!Number.isFinite(targetMs)) return

    let timerId: number | undefined
    let cancelled = false
    let inFlight = false
    let stoppedTerminal = false
    let fastRetries = 0

    const clearTimer = () => {
      if (timerId !== undefined) {
        window.clearTimeout(timerId)
        timerId = undefined
      }
    }

    const isVisible = () => typeof document === 'undefined' || document.visibilityState !== 'hidden'

    const scheduleNextRetry = () => {
      if (cancelled || stoppedTerminal) return
      if (!isVisible()) return
      clearTimer()
      if (fastRetries < MAX_FAST_RETRIES) {
        fastRetries += 1
        timerId = window.setTimeout(triggerRefetch, FAST_RETRY_MS)
      } else {
        timerId = window.setTimeout(triggerRefetch, SLOW_RETRY_MS)
      }
    }

    const triggerRefetch = () => {
      if (cancelled || stoppedTerminal || inFlight) return
      clearTimer()
      inFlight = true
      Promise.resolve()
        .then(() => refetchRef.current({ cancelRefetch: false }))
        .then(
          (result) => {
            inFlight = false
            if (cancelled) return
            if (isTerminalHttpError(extractRefetchError(result))) {
              stoppedTerminal = true
              return
            }
            scheduleNextRetry()
          },
          (err) => {
            inFlight = false
            if (cancelled) return
            if (isTerminalHttpError(err)) {
              stoppedTerminal = true
              return
            }
            scheduleNextRetry()
          },
        )
    }

    const schedule = () => {
      if (cancelled || stoppedTerminal) return
      clearTimer()
      const remainingMs = targetMs - Date.now() + BOUNDARY_SLACK_MS
      if (remainingMs <= 0) {
        triggerRefetch()
        return
      }
      if (remainingMs > MAX_CHUNK_MS) {
        timerId = window.setTimeout(schedule, MAX_CHUNK_MS)
      } else {
        timerId = window.setTimeout(triggerRefetch, remainingMs)
      }
    }

    const reconcileOnWake = () => {
      if (cancelled || stoppedTerminal || !isVisible()) return
      const remainingMs = targetMs - Date.now() + BOUNDARY_SLACK_MS
      if (remainingMs <= 0) {
        triggerRefetch()
      } else {
        schedule()
      }
    }

    const handleVisibilityChange = () => {
      if (isVisible()) {
        reconcileOnWake()
      } else {
        clearTimer()
      }
    }

    const initialRemainingMs = targetMs - Date.now() + BOUNDARY_SLACK_MS
    if (initialRemainingMs <= 0) {
      // Response arrived with a boundary already in the past (e.g. browser clock
      // skew ahead of server): wait one retry tick instead of tight-looping.
      if (isVisible()) {
        fastRetries = 1
        timerId = window.setTimeout(triggerRefetch, FAST_RETRY_MS)
      }
    } else if (isVisible()) {
      schedule()
    }

    if (typeof document !== 'undefined') {
      document.addEventListener('visibilitychange', handleVisibilityChange)
    }
    window.addEventListener('pageshow', reconcileOnWake)
    window.addEventListener('online', reconcileOnWake)

    return () => {
      cancelled = true
      clearTimer()
      if (typeof document !== 'undefined') {
        document.removeEventListener('visibilitychange', handleVisibilityChange)
      }
      window.removeEventListener('pageshow', reconcileOnWake)
      window.removeEventListener('online', reconcileOnWake)
    }
  }, [appKey, wakeAt])
}

export interface FormattedSyncWindowChange {
  /** Compact local display, e.g. "in 2h 15m (5:00 PM)", "shortly (5:00 PM)", or "rechecking…". */
  short: string
  /** Relative countdown only, e.g. "in 2h 15m", "shortly", or "rechecking". */
  relative: string
  /** Local wall clock time only, e.g. "5:00 PM" or "Mon, 5:00 PM". */
  local: string
  /** True when the boundary timestamp has already passed without a fresh read. */
  isOverdue: boolean
  /** Full local + UTC tooltip for precision across time zones. */
  tooltip: string
}

/**
 * Formats an AppProject sync-window boundary timestamp in the user's browser
 * local wall clock alongside a compact relative countdown and a full UTC tooltip.
 */
export function formatSyncWindowNextChange(iso?: string, nowMs = Date.now()): FormattedSyncWindowChange | null {
  if (!iso) return null
  const targetMs = Date.parse(iso)
  if (!Number.isFinite(targetMs)) return null
  const date = new Date(targetMs)
  const diffMs = targetMs - nowMs
  const isOverdue = diffMs <= -5_000
  const includeDate = Math.abs(diffMs) >= 20 * 60 * 60 * 1000
  const local = includeDate
    ? date.toLocaleString([], { weekday: 'short', hour: 'numeric', minute: '2-digit' })
    : date.toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' })

  let relative: string
  if (isOverdue) {
    relative = 'rechecking'
  } else if (diffMs <= 60_000) {
    relative = 'shortly'
  } else if (diffMs < 60 * 60 * 1000) {
    const mins = Math.ceil(diffMs / 60_000)
    relative = mins >= 60 ? 'in 1h' : `in ${mins}m`
  } else if (diffMs < 24 * 60 * 60 * 1000) {
    let hours = Math.floor(diffMs / (60 * 60 * 1000))
    let mins = Math.round((diffMs % (60 * 60 * 1000)) / 60_000)
    if (mins === 60) {
      hours += 1
      mins = 0
    }
    relative = mins > 0 ? `in ${hours}h ${mins}m` : `in ${hours}h`
  } else {
    let days = Math.floor(diffMs / (24 * 60 * 60 * 1000))
    let hours = Math.round((diffMs % (24 * 60 * 60 * 1000)) / (60 * 60 * 1000))
    if (hours === 24) {
      days += 1
      hours = 0
    }
    relative = hours > 0 ? `in ${days}d ${hours}h` : `in ${days}d`
  }

  const utc = date.toISOString().replace(/\.\d{3}Z$/, 'Z')
  const fullLocal = date.toLocaleString([], { weekday: 'short', month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit', timeZoneName: 'short' })
  return {
    short: isOverdue ? 'rechecking…' : `${relative} (${local})`,
    relative,
    local,
    isOverdue,
    tooltip: `${fullLocal} (${utc})`,
  }
}

/**
 * Formats a concise, non-nested-parentheses timing phrase describing what
 * changes next at `syncWindow.nextChange` (e.g. "until 6:00 PM (in 1h 27m)",
 * "manual opens 6:00 PM (in 1h 27m)", "manual closes 6:00 PM (in 1h 27m)", or
 * "rechecking…").
 */
export function formatSyncWindowTimingPhrase(
  syncWindow: Pick<GitOpsSyncWindowSummary, 'manualBlocked' | 'nextState'> | null | undefined,
  change: FormattedSyncWindowChange | null,
): string | null {
  if (!change) return null
  if (change.isOverdue) return 'rechecking…'
  const suffix = `${change.local} (${change.relative})`
  switch (syncWindow?.nextState) {
    case 'allow':
      return `until ${suffix}`
    case 'manual_only':
      return syncWindow.manualBlocked ? `manual opens ${suffix}` : `changes ${suffix}`
    case 'deny':
      return `manual closes ${suffix}`
    default:
      return `changes ${suffix}`
  }
}

/**
 * Formats a grammatical inline suffix for dialog prose immediately following
 * "blocks manual syncs" (e.g. " until 6:00 PM (in 1h)",
 * " (manual sync opens at 6:00 PM, in 1h)", or " (rechecking…)").
 */
export function formatSyncWindowSentenceTiming(
  syncWindow: Pick<GitOpsSyncWindowSummary, 'manualBlocked' | 'nextState'> | null | undefined,
  change: FormattedSyncWindowChange | null,
): string {
  if (!change) return ''
  if (change.isOverdue) return ' (rechecking…)'
  switch (syncWindow?.nextState) {
    case 'allow':
      return ` until ${change.local} (${change.relative})`
    case 'manual_only':
      return syncWindow.manualBlocked
        ? ` (manual sync opens at ${change.local}, ${change.relative})`
        : ` (changes at ${change.local}, ${change.relative})`
    case 'deny':
      return ` (manual sync closes at ${change.local}, ${change.relative})`
    default:
      return ` (next change at ${change.local}, ${change.relative})`
  }
}

export type SyncWindowDialogState = 'loading' | 'unknown' | 'ready'

/**
 * Shared state derivation for SyncOptionsDialog and RollbackDialog across fleet
 * table, detail page, and workload drawer. Distinguishes:
 *   - dialog closed (`undefined`, avoiding closing spinner flashes)
 *   - initial load or uncached fetch (`'loading'`)
 *   - fetch error, backend `'unknown'`, or older Radar omitting `syncWindowStatus` (`'unknown'`)
 *   - authoritative evaluation (`'ready'`)
 */
export function deriveArgoSyncWindowState(
  query: {
    isPending?: boolean
    isFetching?: boolean
    isError?: boolean
    data?: {
      summary?: {
        tool?: string
        kind?: string
        syncWindow?: GitOpsSyncWindowSummary | null
        syncWindowStatus?: 'evaluated' | 'unknown'
      }
    } | null
  },
  open: boolean,
): SyncWindowDialogState | undefined {
  if (!open) return undefined
  if (query.isPending || (query.isFetching && !query.data)) return 'loading'
  if (query.isError) return 'unknown'
  const summary = query.data?.summary
  if (!summary) return 'unknown'
  if (summary.syncWindowStatus === 'unknown') return 'unknown'
  if (summary.tool === 'argocd' && summary.kind === 'Application' && !summary.syncWindow && summary.syncWindowStatus !== 'evaluated') {
    return 'unknown'
  }
  return 'ready'
}
