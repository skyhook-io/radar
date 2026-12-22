import { CloudOff } from 'lucide-react'
import { AlertBanner } from '@skyhook-io/k8s-ui/components/ui/AlertBanner'
import { outageSinceLabel } from './outageSince'

// Radar stays connected when its API server stops answering: the cache keeps
// serving what it last received, so views still read normally. Without this,
// a VPN drop or a sleeping laptop leaves a frozen cluster looking live.
export function APIUnreachableBanner({ since }: { since: string }) {
  const sinceLabel = outageSinceLabel(since)
  return (
    <div className="px-4 pt-3">
      <AlertBanner
        variant="warning"
        icon={CloudOff}
        title={sinceLabel ? `Can't reach the cluster's API server since ${sinceLabel}` : "Can't reach the cluster's API server"}
        message="You're seeing the last state Radar received. Changes are paused until the cluster answers again. Radar keeps checking, and this clears on its own."
      />
    </div>
  )
}
