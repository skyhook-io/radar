import { Lock } from 'lucide-react'
import { EmptyState } from '@skyhook-io/k8s-ui'

interface FeatureUnavailableStateProps {
  feature: string
}

export function FeatureUnavailableState({ feature }: FeatureUnavailableStateProps) {
  return (
    <div className="flex flex-1 min-h-0 items-center justify-center p-6 bg-theme-base">
      <EmptyState
        tone="neutral"
        variant="card"
        icon={Lock}
        headline="Not available"
        body={`${feature} is not available for your role.`}
        className="max-w-md w-full"
      />
    </div>
  )
}
