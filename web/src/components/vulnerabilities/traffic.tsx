import { useNavigate, useSearchParams } from 'react-router-dom'
import { useTrafficAvailable } from '../../api/traffic'
import type { VulnerabilityWorkloadRef } from '../../api/vulnerabilities'

// The kinds Live Traffic draws as one node, so a focus on one of them finds
// it. A Job is left out: the map groups a controlled Job's pods under its
// owner, and the row can't tell whether something controls it.
const TRAFFIC_KINDS = new Set(['Deployment', 'StatefulSet', 'DaemonSet', 'CronJob', 'Rollout'])

export function liveTrafficSearch(w: VulnerabilityWorkloadRef, namespaces: string | null): string {
  const params = new URLSearchParams()
  if (namespaces) params.set('namespaces', namespaces)
  params.set('focus', `${w.namespace}/${w.name}`)
  return params.toString()
}

/**
 * "See traffic": opens Live Traffic focused on an exposed workload. Offered
 * only once a traffic source is known to be available, so the page never
 * links to an empty map. It makes no claim about who reached the workload.
 */
export function SeeTrafficLink({ workload }: { workload: VulnerabilityWorkloadRef }) {
  const offered = TRAFFIC_KINDS.has(workload.kind) && !workload.container
  const available = useTrafficAvailable(offered)
  const navigate = useNavigate()
  const [searchParams] = useSearchParams()
  if (!offered || !available) return null
  return (
    <button
      type="button"
      onClick={(e) => {
        e.stopPropagation()
        navigate({ pathname: '/traffic', search: liveTrafficSearch(workload, searchParams.get('namespaces')) })
      }}
      className="self-start text-xs text-accent-text hover:underline"
    >
      See traffic
    </button>
  )
}
