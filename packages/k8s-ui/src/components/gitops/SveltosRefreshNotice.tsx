import { TimeValue } from '../ui/ScheduleValue'

export function SveltosRefreshNotice({ message, lastUpdatedAt, onRetry }: {
  message: string
  lastUpdatedAt?: number
  onRetry?: () => void
}) {
  return (
    <p role="status" className="flex flex-wrap items-baseline gap-x-2 text-xs text-theme-text-tertiary">
      <span>Could not refresh. {message}</span>
      {lastUpdatedAt ? <span>Last updated <TimeValue timestamp={new Date(lastUpdatedAt).toISOString()} /></span> : null}
      <SveltosRetryButton onRetry={onRetry} />
    </p>
  )
}

export function SveltosRetryButton({ onRetry }: { onRetry?: () => void }) {
  return onRetry && (
    <button type="button" onClick={onRetry} className="text-xs font-medium text-accent-text hover:underline">
      Retry
    </button>
  )
}
