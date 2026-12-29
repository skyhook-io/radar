import { createContext, useContext, useEffect, useState, type ReactNode } from 'react'
import { ExternalLink } from 'lucide-react'

const StoredLogsContext = createContext<{ href: string | undefined; setShownBelow: (shown: boolean) => void }>({
  href: undefined,
  setShownBelow: () => {},
})

/** A log viewer, under a line saying where to go for logs the cluster no longer has. */
export function WithStoredLogs({ href, children }: { href: string | undefined; children: ReactNode }) {
  const [shownBelow, setShownBelow] = useState(false)
  // The wrapper stays when there is no link: adding it once the link arrives
  // would remount the viewer and restart its stream.
  return (
    <StoredLogsContext.Provider value={{ href, setShownBelow }}>
      <div className="flex h-full min-h-0 flex-col">
        {href && !shownBelow && (
          <div className="flex shrink-0 flex-wrap items-baseline gap-x-1.5 border-b border-theme-border px-3 py-1 text-xs text-theme-text-tertiary">
            <span>Radar shows the logs the cluster still has. For older ones:</span>
            <a href={href} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-1 text-accent-text hover:underline">
              Last 24 hours in OpenObserve
              <ExternalLink aria-hidden="true" className="h-3 w-3 shrink-0" />
            </a>
          </div>
        )}
        <div className="min-h-0 flex-1 overflow-auto">{children}</div>
      </div>
    </StoredLogsContext.Provider>
  )
}

/** The same link inside a view that has no logs to show, in place of the line above it. */
export function StoredLogsAction() {
  const { href, setShownBelow } = useContext(StoredLogsContext)
  useEffect(() => {
    setShownBelow(true)
    return () => setShownBelow(false)
  }, [setShownBelow])
  if (!href) return null
  return (
    <div className="mt-3 flex flex-col items-center gap-2 font-sans text-sm">
      <span>OpenObserve may still have its logs.</span>
      <a href={href} target="_blank" rel="noopener noreferrer" className="btn-brand-muted inline-flex items-center gap-1.5 rounded-lg px-3 py-1.5 font-medium">
        Last 24 hours in OpenObserve
        <ExternalLink aria-hidden="true" className="h-3.5 w-3.5 shrink-0" />
      </a>
    </div>
  )
}
