import { kagentWorkspaceRoute } from '../components/kagent/workspaceRoute'
import { agentSandboxWorkspaceRoute } from '../components/agentsandbox/workspaceRoute'
import { capacityWorkspaceRoute } from '../components/capacity/workspaceRoute'
import { cnpgWorkspaceRoute } from '../components/cnpg/workspaceRoute'
import { substrateWorkspaceRoute } from '../components/substrate/workspaceRoute'
import { gpusWorkspaceRoute } from '../components/gpus/workspaceRoute'
import { longhornWorkspaceRoute } from '../components/longhorn/workspaceRoute'
import { veleroWorkspaceRoute } from '../components/velero/workspaceRoute'
import type { WorkspaceRoute } from './workspaceRoute'

export const workspaceRoutes = [cnpgWorkspaceRoute, capacityWorkspaceRoute, veleroWorkspaceRoute, substrateWorkspaceRoute, agentSandboxWorkspaceRoute, kagentWorkspaceRoute, gpusWorkspaceRoute, longhornWorkspaceRoute] as const

export const workspaceLabels = {
  cnpg: cnpgWorkspaceRoute.label,
  capacity: capacityWorkspaceRoute.label,
  velero: veleroWorkspaceRoute.label,
  substrate: substrateWorkspaceRoute.label,
  'agent-sandbox': agentSandboxWorkspaceRoute.label,
  kagent: kagentWorkspaceRoute.label,
  gpus: gpusWorkspaceRoute.label,
  longhorn: longhornWorkspaceRoute.label,
} satisfies Record<WorkspaceRoute['id'], string>

export function workspaceForPath(pathname: string) {
  return workspaceRoutes.find(route => pathname === route.path || pathname.startsWith(`${route.path}/`))
}

export function workspaceForView(view: string) {
  return workspaceRoutes.find(route => route.id === view)
}

export function workspaceContextSwitchSearch(pathname: string, search: URLSearchParams): URLSearchParams {
  return workspaceForPath(pathname)?.contextSwitchSearch?.(pathname, search) ?? new URLSearchParams()
}
