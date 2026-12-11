import { useLocation } from 'react-router-dom'
import { Badge, RadarUpgradeNote } from '@skyhook-io/k8s-ui'
import type { WorkspaceScreenProps } from '../../integrations/workspaceRoute'
import { useRadarFeature } from '../../api/client'
import { getApiBase } from '../../api/config'
import { useGPUAdvisories, useGPUWorkspace } from '../../api/gpus'
import { RadarFeatureUnsupportedError } from '../../api/radarFeatures'
import { useIsFeatureDisabled } from '../../context/NavCustomization'
import { FeatureUnavailableState } from '../ui/FeatureUnavailableState'
import { RefreshFailedNotice, ScreenBody } from '../workspace/layout'
import { useWorkspaceDrawer } from '../workspace/useWorkspaceDrawer'
import { NavTab, NavTabs } from '../ui/NavTabs'
import { withCrossViewParams } from '../../utils/navigation'
import { GPUS_SCREENS, parseGPUsRoute, type GPUsScreen } from './routes'
import { GPUOverview } from './GPUOverview'
import { GPUDevices } from './GPUDevices'
import { GPUWorkloads } from './GPUWorkloads'
import { GPUUndiscoveredState, ListSkeleton, LoadErrorState, useRetriableLoadError } from './shared'

const GPU_TABS: GPUsScreen[] = ['overview', 'devices', 'workloads']

/**
 * Standalone top-level GPUs workspace (full-width beside PrimaryNavRail):
 * Overview (unit-honest Accelerator-Class Ledger + Needs attention), Devices
 * (node/DRA inventory grouped by class), and Workloads (root GPU workloads
 * following the Namespace Picker).
 */
export function GPUView(props: WorkspaceScreenProps) {
  const gpusDisabled = useIsFeatureDisabled('gpus')
  if (gpusDisabled) {
    return <FeatureUnavailableState feature="GPUs" />
  }
  return <GPUViewContent {...props} />
}

function GPUViewContent({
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
  const isOverview = route.screen === 'overview'
  const gpuWorkspaceFeature = useRadarFeature('gpuWorkspace')
  // Only poll /api/gpus/workspace on Overview; Devices and Workloads own their
  // own bounded endpoints without duplicating fleet-wide ledger or holder work.
  const workspaceQuery = useGPUWorkspace(namespaces, { enabled: isOverview })
  const advisories = useGPUAdvisories({ enabled: isOverview && workspaceQuery.data?.discovered === true })
  const loadError = useRetriableLoadError(
    workspaceQuery,
    `${getApiBase()}\0${[...namespaces].sort().join(',')}`,
  )

  const renderContent = () => {
    if (gpuWorkspaceFeature.support === 'unsupported' && gpuWorkspaceFeature.upgrade) {
      return (
        <div className="flex min-h-0 flex-1 items-center justify-center p-6">
          <RadarUpgradeNote requirement={gpuWorkspaceFeature.upgrade} />
        </div>
      )
    }
    if (workspaceQuery.isError && workspaceQuery.error instanceof RadarFeatureUnsupportedError) {
      return (
        <div className="flex min-h-0 flex-1 items-center justify-center p-6">
          <RadarUpgradeNote requirement={workspaceQuery.error.radarUpgrade} />
        </div>
      )
    }

    const data = workspaceQuery.data
    const overviewUndiscovered = isOverview && data !== undefined && !data.discovered
    const unresolvedWaiting =
      Boolean(data?.unresolvedDemand) ||
      data?.waiting?.unscheduledGpuPods?.certainty === 'lower_bound' ||
      data?.waiting?.kueueAwaitingWorkloads?.certainty === 'lower_bound'

    const tabCount = (screen: GPUsScreen): number | undefined => {
      if (!isOverview || !data || !data.discovered) return undefined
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
                    {data?.attentionLowerBound ? '≥' : ''}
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
        ) : loadError.showError ? (
          <LoadErrorState
            title="Could not load GPUs workspace"
            error={loadError.error}
            fallback="Unexpected error while reading GPU inventory."
            retrying={loadError.retrying}
            paused={loadError.paused}
            onRetry={loadError.retry}
          />
        ) : workspaceQuery.isPending && !data ? (
          <ScreenBody>
            <div className="h-6 w-32 animate-pulse rounded bg-theme-elevated" />
            <ListSkeleton label="Loading GPUs workspace" />
          </ScreenBody>
        ) : overviewUndiscovered ? (
          <ScreenBody>
            <RefreshFailedNotice queries={[workspaceQuery]} />
            <GPUUndiscoveredState
              coverage={data?.coverage}
              unresolvedDemand={unresolvedWaiting}
            />
          </ScreenBody>
        ) : data ? (
          <GPUOverview
            data={data}
            dataUpdatedAt={workspaceQuery.dataUpdatedAt}
            isRefetchError={workspaceQuery.isRefetchError}
            refetchError={workspaceQuery.error}
            namespaces={namespaces}
            onInspect={inspect}
            inspected={drawerTarget}
            advisory={advisories.on ? advisories.data : undefined}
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
