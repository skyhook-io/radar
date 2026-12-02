import { useState } from 'react'
import { ShieldAlert, X } from 'lucide-react'
import { AlertBanner, impersonationNotice } from '@skyhook-io/k8s-ui'
import { useCapabilitiesContext } from '../contexts/CapabilitiesContext'

const DISMISS_KEY = 'radar:legacy-impersonation-note-dismissed'

function readDismissed(): boolean {
  try {
    return localStorage.getItem(DISMISS_KEY) === '1'
  } catch {
    return false
  }
}

// How Radar impersonates users on this cluster, when it needs saying: the
// constrained-mode startup check failed, the signed-in account can't be used
// in constrained mode, or a cluster that supports constrained mode still runs
// legacy (a quiet, dismissible note). Older Radars omit the field: nothing.
export function ImpersonationNoticeBanner() {
  const { impersonation } = useCapabilitiesContext()
  const [dismissed, setDismissed] = useState(readDismissed)
  const notice = impersonationNotice(impersonation)
  if (!notice) return null

  if (notice.kind === 'legacy-supported') {
    if (dismissed) return null
    const dismiss = () => {
      setDismissed(true)
      try {
        localStorage.setItem(DISMISS_KEY, '1')
      } catch {
        // Dismissal lasts for this page only.
      }
    }
    return (
      <div className="px-4 pt-3">
        <div className="flex items-start gap-2 rounded-lg border border-theme-border bg-theme-surface px-3 py-2 text-xs text-theme-text-secondary">
          <span className="flex-1 min-w-0">{notice.message}</span>
          <button
            type="button"
            onClick={dismiss}
            aria-label="Dismiss"
            className="shrink-0 rounded p-0.5 text-theme-text-tertiary hover:bg-theme-hover hover:text-theme-text-primary transition-colors"
          >
            <X className="w-3.5 h-3.5" />
          </button>
        </div>
      </div>
    )
  }

  return (
    <div className="px-4 pt-3">
      <AlertBanner
        variant="warning"
        icon={ShieldAlert}
        className="mb-0"
        title={notice.kind === 'unavailable' ? 'Radar can’t act as users on this cluster' : 'Radar can’t act for your account'}
        message={notice.message}
      />
    </div>
  )
}
