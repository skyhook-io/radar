import { Suspense, type ComponentType } from 'react'
import { PaneLoader } from '@skyhook-io/k8s-ui'
import { lazyNamed } from '../utils/lazyNamed'
import type { WorkspaceRoute, WorkspaceScreenProps } from './workspaceRoute'

const KagentView = lazyNamed(() => import('../components/kagent/KagentView'), 'KagentView')
const AgentSandboxView = lazyNamed(() => import('../components/agentsandbox/AgentSandboxView'), 'AgentSandboxView')
const CapacityView = lazyNamed(() => import('../components/capacity/CapacityView'), 'CapacityView')
const CNPGView = lazyNamed(() => import('../components/cnpg/CNPGView'), 'CNPGView')
const SubstrateView = lazyNamed(() => import('../components/substrate/SubstrateView'), 'SubstrateView')
const GPUView = lazyNamed(() => import('../components/gpus/GPUView'), 'GPUView')
const VeleroView = lazyNamed(() => import('../components/velero/VeleroView'), 'VeleroView')
const LonghornView = lazyNamed(() => import('../components/longhorn/LonghornView'), 'LonghornView')

function CapacityWorkspaceScreen({ onOpenResource }: WorkspaceScreenProps) {
  return <CapacityView onOpenResource={onOpenResource} />
}

const screens: Record<WorkspaceRoute['id'], ComponentType<WorkspaceScreenProps>> = {
  kagent: KagentView,
  cnpg: CNPGView,
  capacity: CapacityWorkspaceScreen,
  velero: VeleroView,
  substrate: SubstrateView,
  'agent-sandbox': AgentSandboxView,
  gpus: GPUView,
  longhorn: LonghornView,
}

export function WorkspaceScreen({ workspace, ...props }: WorkspaceScreenProps & { workspace: WorkspaceRoute }) {
  const Component = screens[workspace.id]
  return (
    <Suspense fallback={<PaneLoader className="flex-1 min-h-0 bg-theme-base" />}>
      <Component {...props} />
    </Suspense>
  )
}
