import type { SelectedResource } from '../types'

export interface WorkspaceScreenProps {
  namespaces: string[]
  selectedResource: SelectedResource | null
  onOpenResource: (resource: SelectedResource) => void
  onCloseResource: () => void
  onClearNamespaces: () => void
  onNavigateWithNamespaces?: (path: string, namespaces: string[]) => void
}

export interface WorkspaceRoute {
  id: 'cnpg' | 'capacity' | 'velero' | 'substrate' | 'agent-sandbox' | 'kagent' | 'gpus'
  path: string
  label: string
  navView: 'resources' | 'capacity' | 'gpus'
  namespaceScope: 'view' | 'cluster'
  namespaceFilterTooltip?: string
  pageTitle: (pathname: string) => string
  contextSwitchSearch?: (pathname: string, search: URLSearchParams) => URLSearchParams
}
