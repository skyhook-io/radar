import { Badge, type BadgeSeverity } from '../ui/Badge'
import { SveltosTargetBadge } from './SveltosTargetList'
import type { SveltosTargetExplanation, SveltosTargetingVerdict } from './sveltos-display'

export interface SveltosTargetingEvidenceProps {
  explanation: SveltosTargetExplanation
}

function verdictSeverity(verdict: SveltosTargetingVerdict): BadgeSeverity {
  if (verdict === 'match') return 'success'
  if (verdict === 'unknown') return 'warning'
  return 'neutral'
}

export function SveltosTargetingEvidence({ explanation }: SveltosTargetingEvidenceProps) {
  const {
    verdict,
    reason,
    checks: { items: checkItems, total: checksTotal },
    recorded,
    disagreement,
    delivery,
    profilePaused,
    summaryPaused,
    clusterPaused,
    disconnected,
  } = explanation
  const checks = checkItems ?? []
  const deliveryReason = delivery?.reason

  return (
    <div className="space-y-2 text-xs text-theme-text-secondary">
      {reason && (
        <p className="font-medium text-theme-text-primary">{reason}</p>
      )}
      <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
        <span>
          Radar’s evaluation{' '}
          <Badge severity={verdictSeverity(verdict)}>
            {verdict === 'match' ? 'Matches' : verdict === 'noMatch' ? 'Doesn’t match' : 'Can’t tell'}
          </Badge>
        </span>
        <span>
          Sveltos’ status{' '}
          <Badge severity={recorded === 'match' ? 'info' : 'neutral'}>
            {recorded === 'match'
              ? 'Target recorded'
              : recorded === 'notEvaluated'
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
              <Badge severity={verdictSeverity(result)} size="sm">
                {result === 'match' ? 'Yes' : result === 'noMatch' ? 'No' : 'Unknown'}
              </Badge>
              <span className="break-words">{text}</span>
            </li>
          ))}
        </ul>
      )}
      {checks.length < checksTotal && (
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
