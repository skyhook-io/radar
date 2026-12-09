import { useState } from 'react'
import { useLocation } from 'react-router-dom'
import { Cpu } from 'lucide-react'
import { clsx } from 'clsx'
import { Badge, RadarUpgradeNote } from '@skyhook-io/k8s-ui'
import type { WorkspaceScreenProps } from '../../integrations/workspaceRoute'
import { useRadarFeature } from '../../api/client'
import { useGPUWorkspace } from '../../api/gpus'
import { RadarFeatureUnsupportedError } from '../../api/radarFeatures'
import { ScreenBody, ScreenEmptyState } from '../workspace/layout'
import { useWorkspaceDrawer } from '../workspace/useWorkspaceDrawer'
import { useWorkspaceNavigate } from '../workspace/useWorkspaceNavigate'
import { GPUS_SCREENS, parseGPUsRoute, type GPUsScreen } from './routes'
import { GPUOverview } from './GPUOverview'
import { GPUDevices } from './GPUDevices'
import { GPUWorkloads } from './GPUWorkloads'

const GPU_TABS: GPUsScreen[] = ['overview', 'devices', 'workloads']

/**
 * Standalone top-level GPUs workspace (full-width beside PrimaryNavRail):
 * Overview (unit-honest Accelerator-Class Ledger + Needs attention), Devices
 * (node/DRA inventory grouped by class), and Workloads (root GPU workloads
 * following the Namespace Picker).
 */
export function GPUView({
  namespaces,
  selectedResource,
  onOpenResource,
  onCloseResource,
  onClearNamespaces,
}: WorkspaceScreenProps) {
  const location = useLocation()
  const navigate = useWorkspaceNavigate()
  const route = parseGPUsRoute(location.pathname)
  const { drawerTarget, inspect } = useWorkspaceDrawer({
    selectedResource,
    onOpenResource,
    onCloseResource,
  })
  const isOverview = route.screen === 'overview'
  const [attentionExpanded, setAttentionExpanded] = useState(false)
  const gpuWorkspaceFeature = useRadarFeature('gpuWorkspace')
  // Keep the base 5-row Overview query on a stable key so expanding to 50 GPU
  // issues never takes down the Fleet card, Holders, or tabs if expansion fails.
  const workspaceQuery = useGPUWorkspace(namespaces, { enabled: isOverview })
  const expandedAttentionQuery = useGPUWorkspace(namespaces, {
    enabled: isOverview && attentionExpanded,
    attentionLimit: 50,
  })

  const renderContent = () => {
    if (gpuWorkspaceFeature.support === 'unsupported' && gpuWorkspaceFeature.upgrade) {
      return (
        <div className="flex min-h-0 flex-1 items-center justify-center p-6">
          <RadarUpgradeNote requirement={gpuWorkspaceFeature.upgrade} />
        </div>
      )
    }
    if (workspaceQuery.isError) {
      if (workspaceQuery.error instanceof RadarFeatureUnsupportedError) {
        return (
          <div className="flex min-h-0 flex-1 items-center justify-center p-6">
            <RadarUpgradeNote requirement={workspaceQuery.error.radarUpgrade} />
          </div>
        )
      }
      if (isOverview && !workspaceQuery.data) {
        return (
          <ScreenEmptyState
            icon={Cpu}
            title="Could not load GPUs workspace"
            detail={
              workspaceQuery.error instanceof Error
                ? workspaceQuery.error.message
                : 'Unexpected error while reading GPU inventory.'
            }
            action={
              <button
                type="button"
                onClick={() => workspaceQuery.refetch()}
                className="btn-brand mt-4 px-4 py-2 text-sm font-medium"
              >
                Retry
              </button>
            }
          />
        )
      }
    }

    if (isOverview && workspaceQuery.isPending && !workspaceQuery.data) {
      return (
        <ScreenBody>
          <div className="h-6 w-32 animate-pulse rounded bg-theme-elevated" />
          <div className="space-y-3">
            {[1, 2, 3].map((i) => (
              <div
                key={i}
                className="h-14 animate-pulse rounded-xl border border-theme-border bg-theme-surface"
              />
            ))}
          </div>
        </ScreenBody>
      )
    }

    const baseData = workspaceQuery.data
    const data =
      attentionExpanded && baseData && expandedAttentionQuery.data
        ? {
            ...baseData,
            attention: expandedAttentionQuery.data.attention,
            attentionTotal: expandedAttentionQuery.data.attentionTotal,
            attentionLowerBound: expandedAttentionQuery.data.attentionLowerBound,
          }
        : baseData
    if (isOverview && (!data || !data.discovered)) {
      const coverageStates = Object.values(data?.coverage ?? {}).map((c) => c?.state)
      const syncing = coverageStates.some((s) => s === 'syncing')
      const incomplete =
        coverageStates.some(
          (s) => s === 'denied' || s === 'partial' || s === 'uncached' || s === 'error',
        ) ||
        data?.waiting?.unscheduledGpuPods?.certainty === 'lower_bound' ||
        data?.waiting?.kueueAwaitingWorkloads?.certainty === 'lower_bound'
      if (syncing) {
        return (
          <ScreenEmptyState
            icon={Cpu}
            title="Loading GPU inventory"
            detail="Cluster GPU caches are still syncing. GPU classes will appear automatically once inventory is ready."
          />
        )
      }
      if (incomplete) {
        return (
          <ScreenEmptyState
            icon={Cpu}
            title="Could not verify GPU inventory"
            detail="No GPUs were found in what Radar can read, but visibility into one or more GPU sources (Nodes, Pods, DRA, or Kueue) is limited with your current permissions or scope."
          />
        )
      }
      return (
        <ScreenEmptyState
          icon={Cpu}
          title="No GPUs detected"
          detail="Radar shows the GPUs view when a cluster has GPU nodes, active GPU Pods, active Kueue GPU Workloads, or populated GPU DRA devices/claims visible to you."
        />
      )
    }

    const tabCount = (screen: GPUsScreen): number | undefined => {
      if (!isOverview || !data) return undefined
      if (screen === 'devices' && data.deviceAttentionCount > 0) return data.deviceAttentionCount
      if (screen === 'workloads') {
        // Scope the Workloads tab badge to the active Namespace Picker filter so
        // clicking it never opens an empty filtered list under a non-zero badge.
        const scopedCount =
          namespaces.length > 0
            ? (data.workloadsInScope?.attentionCount ?? 0)
            : data.workloadAttentionCount
        if (scopedCount > 0) return scopedCount
      }
      return undefined
    }

    return (
      <>
        <nav
          aria-label="GPUs sections"
          className="flex shrink-0 items-center gap-1 border-b border-theme-border bg-theme-surface/60 px-5 xl:px-7"
        >
          {GPU_TABS.map((screen) => {
            const active = route.screen === screen
            const count = tabCount(screen)
            return (
              <button
                key={screen}
                type="button"
                aria-current={active ? 'page' : undefined}
                onClick={() => navigate(GPUS_SCREENS[screen].path)}
                className={clsx(
                  'relative inline-flex items-center gap-1.5 px-3 py-2.5 text-sm font-medium transition-colors',
                  active
                    ? 'text-theme-text-primary'
                    : 'text-theme-text-tertiary hover:text-theme-text-secondary',
                )}
              >
                <span>{GPUS_SCREENS[screen].label}</span>
                {count !== undefined && (
                  <Badge severity="warning" size="sm">
                    {data?.attentionLowerBound ? '≥' : ''}
                    {count}
                  </Badge>
                )}
                {active && (
                  <span
                    aria-hidden
                    className="absolute inset-x-1.5 bottom-0 h-[2px] rounded-full bg-accent"
                  />
                )}
              </button>
            )
          })}
        </nav>

        {route.screen === 'devices' ? (
          <GPUDevices onInspect={inspect} inspected={drawerTarget} />
        ) : route.screen === 'workloads' ? (
          <GPUWorkloads
            namespaces={namespaces}
            onClearNamespaces={onClearNamespaces}
            onInspect={inspect}
            inspected={drawerTarget}
          />
        ) : data ? (
          <GPUOverview
            data={data}
            dataUpdatedAt={workspaceQuery.dataUpdatedAt}
            isRefetchError={workspaceQuery.isRefetchError}
            refetchError={workspaceQuery.error}
            namespaces={namespaces}
            onInspect={inspect}
            inspected={drawerTarget}
            attentionExpanded={attentionExpanded}
            attentionExpanding={attentionExpanded && expandedAttentionQuery.isFetching && !expandedAttentionQuery.data}
            attentionExpandError={attentionExpanded && expandedAttentionQuery.isError ? expandedAttentionQuery.error : null}
            onRetryAttentionExpand={() => {
              void expandedAttentionQuery.refetch()
            }}
            onToggleAttentionExpanded={() => setAttentionExpanded((v) => !v)}
          />
        ) : null}
      </>
    )
  }

  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col bg-theme-base">
      {renderContent()}
    </div>
  )
}
