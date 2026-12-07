import { useMemo } from 'react'
import { Cpu } from 'lucide-react'
import type { SidebarCategoryWorkspace } from '@skyhook-io/k8s-ui'
import { useRadarFeature } from '../../api/client'
import { useGPUSidebarDiscovery } from '../../api/gpus'
import { useWorkspaceNavigate } from '../workspace/useWorkspaceNavigate'
import { GPUS_SCREENS, type GPUsScreen } from './routes'

/** Standalone Resources sidebar Integrations category key (not coupled to any CRD API group). */
export const GPUS_SIDEBAR_CATEGORY = 'GPUs'

/**
 * GPUs in the sidebar's Integrations block: shown only when real GPU evidence
 * is discovered cluster-wide (independent of the Namespace Picker) and the
 * connected Radar advertises `gpuWorkspace`. Uses the lightweight `?view=sidebar`
 * mode so non-GPU screens skip telemetry probes and workload ownership walks.
 */
export function useGPUSidebarWorkspace({
  active,
}: {
  /** Which /gpus screen is currently active, if any. */
  active?: GPUsScreen
} = {}): Record<string, SidebarCategoryWorkspace> | undefined {
  const navigate = useWorkspaceNavigate()
  const { support } = useRadarFeature('gpuWorkspace')
  const enabled = support !== 'unsupported'
  const { data } = useGPUSidebarDiscovery({ enabled })

  return useMemo(() => {
    if (!enabled || !data?.discovered) return undefined
    const label = data.onlyOtherAccelerators ? 'Accelerators' : 'GPUs'
    const totalAttention = data.attentionTotal
    const lowerBound = data.attentionLowerBound
    const deviceCount = data.deviceAttentionCount
    const workloadCount = data.workloadAttentionCount

    return {
      [GPUS_SIDEBAR_CATEGORY]: {
        standalone: true,
        label,
        icon: Cpu,
        count: totalAttention > 0 ? totalAttention : undefined,
        countLowerBound: totalAttention > 0 ? lowerBound : undefined,
        countTitle:
          totalAttention > 0
            ? `${lowerBound ? '≥' : ''}${totalAttention} GPU attention ${totalAttention === 1 ? 'item' : 'items'}`
            : undefined,
        countScope: 'cluster-wide',
        destinations: [
          {
            id: 'overview',
            label: GPUS_SCREENS.overview.label,
            active: active === 'overview',
            onSelect: () => navigate(GPUS_SCREENS.overview.path),
          },
          {
            id: 'devices',
            label: GPUS_SCREENS.devices.label,
            active: active === 'devices',
            count: deviceCount > 0 ? deviceCount : undefined,
            countLowerBound: deviceCount > 0 ? lowerBound : undefined,
            onSelect: () => navigate(GPUS_SCREENS.devices.path),
          },
          {
            id: 'workloads',
            label: GPUS_SCREENS.workloads.label,
            active: active === 'workloads',
            count: workloadCount > 0 ? workloadCount : undefined,
            countLowerBound: workloadCount > 0 ? lowerBound : undefined,
            onSelect: () => navigate(GPUS_SCREENS.workloads.path),
          },
        ],
      },
    }
  }, [enabled, data, active, navigate])
}
