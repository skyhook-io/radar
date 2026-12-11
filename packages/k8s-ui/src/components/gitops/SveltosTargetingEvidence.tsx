import { Badge } from '../ui/Badge'
import { SveltosTargetBadge } from './SveltosTargetList'
import type { SveltosTargetExplanation } from './sveltos-display'

export interface SveltosTargetingEvidenceProps {
  explanation: SveltosTargetExplanation
}

export function SveltosTargetingEvidence({ explanation }: SveltosTargetingEvidenceProps) {
  const {
    verdict,
    checks: rawChecks,
    checksTotal,
    checksTruncated,
    recorded,
    disagreement,
    delivery,
    profilePaused,
    summaryPaused,
    clusterPaused,
    disconnected,
  } = explanation
  const checks = rawChecks ?? []
  const deliveryReason = delivery?.reason

  return (
    <div className="space-y-2 text-xs text-theme-text-secondary">
      <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
        <span>
          Radar’s evaluation{' '}
          <Badge severity="neutral">
            {verdict === 'match' ? 'Matches' : verdict === 'no-match' ? 'Doesn’t match' : 'Can’t tell'}
          </Badge>
        </span>
        <span>
          Sveltos’ status{' '}
          <Badge severity="neutral">
            {recorded === 'match'
              ? 'Target recorded'
              : recorded === 'not-evaluated'
                ? 'Targets not evaluated'
                : 'No target recorded'}
          </Badge>
        </span>
      </div>
      {disagreement && (
        <p>
          {profilePaused
            ? 'The recorded status differs. A paused profile keeps its last recorded targets.'
            : verdict === 'match'
              ? 'Sveltos hasn’t recorded this match yet. It may need to re-evaluate the profile.'
              : 'Sveltos’ last recorded evaluation differs. It can also add targets for dependent profiles.'}
        </p>
      )}
      {checks.length > 0 && (
        <ul className="space-y-1">
          {checks.map(({ result, text }, index) => (
            <li key={index} className="flex items-baseline gap-2">
              <Badge severity="neutral" size="sm">
                {result === 'match' ? 'Yes' : result === 'no-match' ? 'No' : 'Unknown'}
              </Badge>
              <span className="break-words">{text}</span>
            </li>
          ))}
        </ul>
      )}
      {checksTruncated && (
        <p className="text-theme-text-tertiary">
          {checksTotal !== undefined && checksTotal > checks.length
            ? `Showing ${checks.length} of ${checksTotal} checks to fit the response size limit.`
            : 'Some targeting checks were omitted to fit the response size limit.'}
        </p>
      )}
      {recorded === 'match' && (
        <div className="flex flex-wrap items-baseline gap-2">
          <span>Delivery</span>
          {delivery ? <SveltosTargetBadge state={delivery.state} /> : <Badge severity="neutral">Unknown</Badge>}
          {deliveryReason && <span className="min-w-0 break-words">{deliveryReason}</span>}
        </div>
      )}
      {profilePaused && <p>Profile reconciliation is paused.</p>}
      {!profilePaused && summaryPaused && <p>ClusterSummary reconciliation is paused.</p>}
      {recorded === 'match' && clusterPaused && <p>Cluster reconciliation is paused.</p>}
      {recorded === 'match' && disconnected && <p>Sveltos reports the cluster as not connected.</p>}
    </div>
  )
}
