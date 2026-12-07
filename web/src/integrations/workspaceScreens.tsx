import { KagentView } from '../components/kagent/KagentView'
import type { ComponentType } from 'react'
import { AgentSandboxView } from '../components/agentsandbox/AgentSandboxView'
import { CapacityView } from '../components/capacity/CapacityView'
import { CNPGView } from '../components/cnpg/CNPGView'
import { SubstrateView } from '../components/substrate/SubstrateView'
import { GPUView } from '../components/gpus/GPUView'
import { VeleroView } from '../components/velero/VeleroView'
import type { WorkspaceRoute, WorkspaceScreenProps } from './workspaceRoute'

const screens: Record<WorkspaceRoute['id'], ComponentType<WorkspaceScreenProps>> = {
  kagent: KagentView,
  cnpg: CNPGView,
  capacity: ({ onOpenResource }) => <CapacityView onOpenResource={onOpenResource} />,
  velero: VeleroView,
  substrate: SubstrateView,
  'agent-sandbox': AgentSandboxView,
  gpus: GPUView,
}

export function WorkspaceScreen({ workspace, ...props }: WorkspaceScreenProps & { workspace: WorkspaceRoute }) {
  const Component = screens[workspace.id]
  return <Component {...props} />
}
