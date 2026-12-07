import { useLocation } from 'react-router-dom'
import { Cpu } from 'lucide-react'
import { RadarUpgradeNote } from '@skyhook-io/k8s-ui'
import type { WorkspaceScreenProps } from '../../integrations/workspaceRoute'
import { useAPIResources } from '../../api/apiResources'
import { useGPUWorkspace } from '../../api/gpus'
import { RadarFeatureUnsupportedError } from '../../api/radarFeatures'
import { useMediaQuery } from '../../hooks/useMediaQuery'
import { useIntegrationSidebars } from '../../integrations/sidebarWorkspaces'
import { WorkspaceFrame } from '../workspace/WorkspaceFrame'
import { ScreenBody, ScreenEmptyState } from '../workspace/layout'
import { useWorkspaceDrawer } from '../workspace/useWorkspaceDrawer'
import { parseGPUsRoute } from './routes'
import { GPUOverview } from './GPUOverview'
import { GPUDevices } from './GPUDevices'
import { GPUWorkloads } from './GPUWorkloads'

/**
 * The GPUs workspace: Overview (unit-honest Accelerator-Class Ledger + Needs
 * attention), Devices (node inventory grouped by class), and Workloads (root
 * GPU workloads following the Namespace Picker).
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
  const compactNavigation = useMediaQuery('(max-width: 1100px)')
  const { data: apiResources } = useAPIResources()
  const sidebarWorkspace = useIntegrationSidebars({
    apiResources,
    namespaces,
    gpus: { active: route.screen },
  })
  const { drawerTarget, inspect } = useWorkspaceDrawer({
    selectedResource,
    onOpenResource,
    onCloseResource,
  })
  const workspaceQuery = useGPUWorkspace(namespaces)

  const renderContent = () => {
    if (workspaceQuery.isError) {
      if (workspaceQuery.error instanceof RadarFeatureUnsupportedError) {
        return (
          <div className="flex min-h-0 flex-1 items-center justify-center p-6">
            <RadarUpgradeNote requirement={workspaceQuery.error.radarUpgrade} />
          </div>
        )
      }
      if (!workspaceQuery.data) {
        return (
          <ScreenEmptyState
            icon={Cpu}
            title="Could not load GPUs workspace"
            detail={
              workspaceQuery.error instanceof Error
                ? workspaceQuery.error.message
                : 'Unexpected error while reading GPU inventory.'
            }
          />
        )
      }
    }

    if (workspaceQuery.isPending && !workspaceQuery.data) {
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

    const data = workspaceQuery.data
    if (!data || !data.discovered) {
      const nodesState = data?.coverage.nodes?.state
      const podsState = data?.coverage.pods?.state
      const syncing = nodesState === 'syncing' || podsState === 'syncing'
      const incomplete =
        nodesState === 'denied' ||
        nodesState === 'uncached' ||
        nodesState === 'error' ||
        podsState === 'denied' ||
        podsState === 'partial' ||
        podsState === 'uncached' ||
        podsState === 'error'
      if (syncing) {
        return (
          <ScreenEmptyState
            icon={Cpu}
            title="Loading GPU inventory"
            detail="Node and Pod caches are still syncing. GPU classes will appear automatically once inventory is ready."
          />
        )
      }
      if (incomplete) {
        return (
          <ScreenEmptyState
            icon={Cpu}
            title="Could not verify GPU inventory"
            detail="No GPUs were found in what Radar can read, but cluster Node or Pod visibility is limited with your current permissions or scope."
          />
        )
      }
      return (
        <ScreenEmptyState
          icon={Cpu}
          title="No GPUs detected"
          detail="Radar shows the GPUs workspace when a cluster has GPU nodes, active GPU Pods, active Kueue GPU Workloads, or populated GPU DRA devices/claims visible to you."
        />
      )
    }

    if (route.screen === 'devices') {
      return <GPUDevices onInspect={inspect} inspected={drawerTarget} />
    }
    if (route.screen === 'workloads') {
      return (
        <GPUWorkloads
          namespaces={namespaces}
          onClearNamespaces={onClearNamespaces}
          onInspect={inspect}
          inspected={drawerTarget}
        />
      )
    }
    return (
      <GPUOverview
        data={data}
        dataUpdatedAt={workspaceQuery.dataUpdatedAt}
        isRefetchError={workspaceQuery.isRefetchError}
        refetchError={workspaceQuery.error}
        namespaces={namespaces}
        onInspect={inspect}
        inspected={drawerTarget}
      />
    )
  }

  return (
    <WorkspaceFrame
      namespaces={namespaces}
      categoryWorkspaces={sidebarWorkspace}
      compactNavigation={compactNavigation}
    >
      {renderContent()}
    </WorkspaceFrame>
  )
}
