import { useLocation } from 'react-router-dom'
import { Cpu } from 'lucide-react'
import { Badge, RadarUpgradeNote } from '@skyhook-io/k8s-ui'
import type { WorkspaceScreenProps } from '../../integrations/workspaceRoute'
import { getApiBase } from '../../api/config'
import { useGPUWorkspace } from '../../api/gpus'
import { RadarFeatureUnsupportedError } from '../../api/radarFeatures'
import { ScreenBody, ScreenEmptyState } from '../workspace/layout'
import { useWorkspaceDrawer } from '../workspace/useWorkspaceDrawer'
import { NavTab, NavTabs } from '../ui/NavTabs'
import { withCrossViewParams } from '../../utils/navigation'
import { GPUS_SCREENS, parseGPUsRoute, type GPUsScreen } from './routes'
import { GPUOverview } from './GPUOverview'
import { GPUDevices } from './GPUDevices'
import { GPUWorkloads } from './GPUWorkloads'
import { ListSkeleton, LoadErrorState, useRetriableLoadError } from './shared'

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
  const route = parseGPUsRoute(location.pathname)
  const { drawerTarget, inspect } = useWorkspaceDrawer({
    selectedResource,
    onOpenResource,
    onCloseResource,
  })
  const workspaceQuery = useGPUWorkspace(namespaces)
  const loadError = useRetriableLoadError(
    workspaceQuery,
    `${getApiBase()}\0${[...namespaces].sort().join(',')}`,
  )

  const renderContent = () => {
    if (workspaceQuery.isError && workspaceQuery.error instanceof RadarFeatureUnsupportedError) {
      return (
        <div className="flex min-h-0 flex-1 items-center justify-center p-6">
          <RadarUpgradeNote requirement={workspaceQuery.error.radarUpgrade} />
        </div>
      )
    }
    if (loadError.showError) {
      return (
        <LoadErrorState
          title="Could not load GPUs workspace"
          error={loadError.error}
          fallback="Unexpected error while reading GPU inventory."
          retrying={loadError.retrying}
          paused={loadError.paused}
          onRetry={loadError.retry}
        />
      )
    }

    if (workspaceQuery.isPending && !workspaceQuery.data) {
      return (
        <ScreenBody>
          <div className="h-6 w-32 animate-pulse rounded bg-theme-elevated" />
          <ListSkeleton label="Loading GPUs workspace" />
        </ScreenBody>
      )
    }

    const data = workspaceQuery.data
    if (!data || !data.discovered) {
      const coverageStates = Object.values(data?.coverage ?? {}).map((c) => c?.state)
      const syncing = coverageStates.some((s) => s === 'syncing')
      const incomplete = coverageStates.some(
        (s) => s === 'denied' || s === 'partial' || s === 'uncached' || s === 'error',
      )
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
      if (screen === 'devices' && data.deviceAttentionCount > 0) return data.deviceAttentionCount
      if (screen === 'workloads' && data.workloadAttentionCount > 0) return data.workloadAttentionCount
      return undefined
    }

    return (
      <>
        <NavTabs label="GPUs sections" className="shrink-0 bg-theme-surface/60 px-5 xl:px-7">
          {GPU_TABS.map((screen) => {
            const count = tabCount(screen)
            return (
              <NavTab
                key={screen}
                to={withCrossViewParams(GPUS_SCREENS[screen].path, location.search)}
                active={route.screen === screen}
              >
                <span>{GPUS_SCREENS[screen].label}</span>
                {count !== undefined && (
                  <Badge severity="warning" size="sm">
                    {data.attentionLowerBound ? '≥' : ''}
                    {count}
                  </Badge>
                )}
              </NavTab>
            )
          })}
        </NavTabs>

        {route.screen === 'devices' ? (
          <GPUDevices onInspect={inspect} inspected={drawerTarget} />
        ) : route.screen === 'workloads' ? (
          <GPUWorkloads
            namespaces={namespaces}
            onClearNamespaces={onClearNamespaces}
            onInspect={inspect}
            inspected={drawerTarget}
          />
        ) : (
          <GPUOverview
            data={data}
            dataUpdatedAt={workspaceQuery.dataUpdatedAt}
            isRefetchError={workspaceQuery.isRefetchError}
            refetchError={workspaceQuery.error}
            namespaces={namespaces}
            onInspect={inspect}
            inspected={drawerTarget}
          />
        )}
      </>
    )
  }

  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col bg-theme-base">
      {renderContent()}
    </div>
  )
}
