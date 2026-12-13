import { Layers3 } from 'lucide-react'
import { clsx } from 'clsx'
import { StatusDot, type StatusTone } from '@skyhook-io/k8s-ui'
import { getAcceleratorResourceSummary, type AcceleratorResourceEntry } from '@skyhook-io/k8s-ui/utils/extended-resources'
import { useCapacityOverview } from '../../api/client'
import { useIsFeatureDisabled } from '../../context/NavCustomization'
import { useCapabilitiesContext } from '../../contexts/CapabilitiesContext'
import { coverageIsLowerBound, formatActionReasons, humanizeCode } from '../capacity/shared'
import { Tooltip } from '../ui/Tooltip'

// CapacityCard surfaces the cluster's capacity posture on the Home dashboard
// so morning triage reaches the Capacity view without knowing it exists. It
// renders whenever the cluster has a capacity story: Karpenter available, a
// Karpenter the caller is denied (softened rows, honest header — the denied
// Overview shape carries real node/pod truth), detected managers/groups on a
// Karpenter-less cluster, or recognized positive GPU/accelerator allocatable
// quantities (bare-metal / NKP / vCluster GPU clusters). Ordinary CPU-only
// bare clusters with no story keep a quiet Home.
// Numbers the backend omitted (RBAC-denied / unobserved) render as "—",
// never zero.
export function CapacityCard({ onNavigate }: { onNavigate: () => void }) {
  const capacityDisabled = useIsFeatureDisabled('capacity')
  const karpenterState = useCapabilitiesContext().karpenter?.state
  const mayHaveStory =
    !capacityDisabled &&
    (karpenterState === 'available' || karpenterState === 'denied' || karpenterState === 'not_detected')
  const { data } = useCapacityOverview({ enabled: mayHaveStory })
  if (!mayHaveStory || !data) return null
  const karpenterDenied = data.state === 'denied'
  const karpenterless = data.state === 'not_detected'
  if (!karpenterDenied && !karpenterless && data.state !== 'available') return null
  const accelerators = getAcceleratorResourceSummary(data.summary.clusterScheduling?.allocatable?.resources)
  const hasAccelerators = accelerators.length > 0
  if (karpenterless && (data.summary.managers?.length ?? 0) === 0 && data.groups.length === 0 && !hasAccelerators)
    return null

  const actions = data.summary.actions ?? []
  const worst = actions.find((a) => a.highestSeverity === 'critical') ?? actions.find((a) => a.highestSeverity === 'warning')
  // A denied Karpenter must not read as healthy: "no signals" would be a
  // claim about a fleet this identity cannot see.
  const headerTone = karpenterDenied
    ? 'text-theme-text-tertiary'
    : worst
      ? worst.highestSeverity === 'critical'
        ? 'text-red-500'
        : 'text-amber-400'
      : 'text-emerald-500'
  const headerLabel = karpenterDenied
    ? 'Karpenter view unavailable'
    : worst
      ? humanizeCode(worst.code)
      : 'No active signals'

  // Namespace-scoped pod coverage hides pending pods this identity cannot see,
  // so the count is a floor — it must not read as the cluster total.
  const pendingIsLowerBound = coverageIsLowerBound(data.coverage.pods)
  const pendingStat = {
    label: 'Pending pods',
    value: absentAsDash(data.summary.pendingPodCount, pendingIsLowerBound ? '≥' : ''),
  }
  const hasManagers = (data.summary.managers?.length ?? 0) > 0
  const allocCertainty = data.summary.clusterScheduling?.allocatable?.certainty
  const accelStat = hasAccelerators ? formatAcceleratorStat(accelerators, allocCertainty) : null
  const stats: { label: string; value: string; hint?: string }[] = karpenterless
    ? [
        { label: 'Node groups', value: `${data.groups.length}` },
        pendingStat,
        accelStat && !hasManagers ? accelStat : { label: 'Managers', value: `${data.summary.managers?.length ?? 0}` },
        { label: 'Nodes', value: absentAsDash(data.summary.nodeCount) },
      ]
    : [
        { label: 'NodePools', value: absentAsDash(data.summary.poolCount) },
        pendingStat,
        { label: 'NodeClaims', value: absentAsDash(data.summary.claimCount) },
        { label: 'Nodes', value: absentAsDash(data.summary.nodeCount) },
      ]

  return (
    <button
      type="button"
      onClick={onNavigate}
      className="group h-[260px] rounded-xl bg-theme-surface shadow-theme-sm hover:-translate-y-1 hover:shadow-theme-md transition-all duration-200 text-left animate-fade-in-up"
    >
      <div className="flex flex-col h-full w-full">
        <div className="flex items-center justify-between px-5 py-3 border-b border-theme-border/50">
          <div className="flex items-center gap-2">
            <Layers3 className={clsx('h-4 w-4', headerTone)} />
            <span className={clsx('text-xs font-semibold uppercase tracking-wider', headerTone)}>
              Capacity
            </span>
          </div>
          <span className={clsx('max-w-[55%] truncate text-[11px] font-medium', headerTone)}>{headerLabel}</span>
        </div>

        <div className="flex-1 min-h-0 px-5 py-3">
          <div className="grid grid-cols-2 gap-x-4 gap-y-3">
            {stats.map((stat) => (
              <div key={stat.label}>
                <Tooltip content={stat.hint}>
                  <span className="block text-lg font-semibold tabular-nums text-theme-text-primary">{stat.value}</span>
                </Tooltip>
                <div className="text-[11px] text-theme-text-tertiary">{stat.label}</div>
              </div>
            ))}
          </div>
          {actions.length > 0 && (
            <div className="mt-3 space-y-1">
              {actions.slice(0, 2).map((action) => (
                <div key={action.code} className="flex items-center gap-1.5 text-[11px] text-theme-text-secondary">
                  <StatusDot tone={actionSeverityTone(action.highestSeverity)} size="xs" className="shrink-0" />
                  <span className="truncate">
                    {humanizeCode(action.code)}
                    {(() => {
                      const detail = formatActionReasons(action.reasons)
                      return detail ? `: ${detail}` : action.count > 1 ? ` (${action.count})` : ''
                    })()}
                  </span>
                </div>
              ))}
            </div>
          )}
        </div>

        <div className="px-5 py-2.5 border-t border-theme-border/50 text-[11px] text-theme-text-tertiary group-hover:text-theme-text-secondary transition-colors">
          Open Capacity →
        </div>
      </div>
    </button>
  )
}

function actionSeverityTone(severity: string | undefined): StatusTone {
  if (severity === 'critical') return 'unhealthy'
  if (severity === 'warning') return 'degraded'
  return 'neutral'
}

// ClusterScheduling.allocatable sums extended resources across every node,
// where a single key like nvidia.com/gpu may span exclusive cards, single-mode
// MIG slices, or time-sliced shares; only node labels (the GPUs workspace)
// can tell them apart. So the card names what kind of accelerator is there
// and never prints a unit sum. The resource keys are on hover.
function formatAcceleratorStat(
  entries: AcceleratorResourceEntry[],
  certainty: string | undefined,
): { label: string; value: string; hint: string } {
  const allGpu = entries.every((e) => e.isGpu)
  const prefix = certainty && certainty !== 'exact' ? '≥ ' : ''
  const label = allGpu ? 'GPUs' : 'Accelerators'
  const names = [...new Set(entries.map((e) => acceleratorTypeName(e.key)))]
  const value =
    names.length === 1 ? names[0] : `${prefix}${names.length} ${allGpu ? 'GPU types' : 'types'}`
  const keys = entries.map((e) => e.key).join(', ')
  return { label, value, hint: prefix ? `${keys}. Some Nodes could not be read, so there may be other types.` : keys }
}

// Reads as a prefix of the stat label: "NVIDIA GPUs", "MIG GPUs", "TPU Accelerators".
function acceleratorTypeName(key: string): string {
  if (key.endsWith('.shared')) return 'Shared'
  if (key.startsWith('nvidia.com/mig-')) return 'MIG'
  if (key === 'nvidia.com/vgpu') return 'Virtual'
  if (key.startsWith('aws.amazon.com/neuron')) return 'AWS Neuron'
  if (key === 'google.com/tpu') return 'TPU'
  if (key === 'habana.ai/gaudi') return 'Gaudi'
  const domain = key.split('/')[0]
  if (domain === 'nvidia.com') return 'NVIDIA'
  if (domain === 'amd.com') return 'AMD'
  if (domain === 'gpu.intel.com') return 'Intel'
  return domain
}

function absentAsDash(value: number | undefined, prefix = ''): string {
  return value === undefined ? '—' : `${prefix}${value}`
}
