import type { WorkspaceRoute } from '../../integrations/workspaceRoute'
import { GPUS_PATH, GPUS_SCREENS, parseGPUsRoute } from './routes'

export const gpusWorkspaceRoute: WorkspaceRoute = {
  id: 'gpus',
  path: GPUS_PATH,
  label: 'GPUs',
  navView: 'resources',
  namespaceScope: 'view',
  pageTitle(pathname) {
    const route = parseGPUsRoute(pathname)
    return GPUS_SCREENS[route.screen].title
  },
}
