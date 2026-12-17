import { ShieldAlert } from 'lucide-react'
import { AlertBanner } from '@skyhook-io/k8s-ui/components/ui/AlertBanner'
import { impersonationNotice } from '@skyhook-io/k8s-ui/utils/access-reason'
import { useCapabilitiesContext } from '../contexts/CapabilitiesContext'

// Shown when constrained impersonation is on but its startup check failed, so
// Radar refuses every call it would make as a user. Older Radars omit the field: nothing.
export function ImpersonationNoticeBanner() {
  const { impersonation } = useCapabilitiesContext()
  const notice = impersonationNotice(impersonation)
  if (!notice) return null

  return (
    <div className="px-4 pt-3">
      <AlertBanner
        variant="warning"
        icon={ShieldAlert}
        className="mb-0"
        title="Radar can’t act as users on this cluster"
        message={notice.message}
      />
    </div>
  )
}
