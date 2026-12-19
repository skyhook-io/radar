import { ExternalLink } from 'lucide-react'

/** Where to go for logs the cluster no longer has. */
export function StoredLogsBar({ href }: { href: string }) {
  return (
    <div className="flex shrink-0 flex-wrap items-baseline gap-x-1.5 border-b border-theme-border px-3 py-1 text-xs text-theme-text-tertiary">
      <span>Radar shows the logs the cluster still has. For older ones:</span>
      <a href={href} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-1 text-accent-text hover:underline">
        Last 24 hours in OpenObserve
        <ExternalLink aria-hidden="true" className="h-3 w-3 shrink-0" />
      </a>
    </div>
  )
}
