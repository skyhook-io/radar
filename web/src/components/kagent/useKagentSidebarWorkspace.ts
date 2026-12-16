import { useMemo } from 'react'
import { useLocation } from 'react-router-dom'
import { Bot } from 'lucide-react'
import type { SidebarCategoryWorkspace } from '@skyhook-io/k8s-ui'
import type { APIResource } from '../../types'
import { useCapabilities, useRadarFeature } from '../../api/client'
import { useKagentWorkspace } from '../../api/kagent'
import { useWorkspaceNavigate } from '../workspace/useWorkspaceNavigate'
import { AGENTS_SIDEBAR_CATEGORY } from '../workspace/sidebar'
import { KAGENT_AGENTS_PATH, KAGENT_AGENT_KIND, KAGENT_GENERIC_AGENTS_PATH, KAGENT_KINDS, LEGACY_KAGENT_GROUP } from './routes'

export const KAGENT_SIDEBAR_SECTION = 'kagent'
export function kagentAgentsServed(apiResources: APIResource[] | undefined, group = KAGENT_AGENT_KIND.group): boolean {
  return !!apiResources?.some((r) => r.group === group && r.name === KAGENT_AGENT_KIND.name)
}
export function useKagentSidebarWorkspace({
  apiResources,
  namespaces = [],
}: {
  apiResources: APIResource[] | undefined
  namespaces?: string[]
}): Record<string, SidebarCategoryWorkspace> | undefined {
  const navigate = useWorkspaceNavigate()
  const location = useLocation()
  const served = kagentAgentsServed(apiResources)
  const legacyServed = kagentAgentsServed(apiResources, LEGACY_KAGENT_GROUP)
  const feature = useRadarFeature('kagentWorkspace')
  const { isPending: checking } = useCapabilities()
  const workspace = useKagentWorkspace(namespaces, served)
  const ready = feature.support === 'supported'
  return useMemo(() => {
    if (!served && legacyServed) {
      return {
        [AGENTS_SIDEBAR_CATEGORY]: {
          tools: 'kagent',
          icon: Bot,
          destinations: [
            { id: 'kagent-overview', label: 'Overview', section: KAGENT_SIDEBAR_SECTION, active: location.pathname === '/kagent', onSelect: () => navigate('/kagent') },
            ...Object.entries(KAGENT_KINDS).flatMap(([name, { kind, label }]) => {
              if (!apiResources?.some((r) => r.group === LEGACY_KAGENT_GROUP && r.name === name)) return []
              const path = `/resources/${name}`
              return [{
                id: `kagent-legacy-${name}`,
                label,
                section: KAGENT_SIDEBAR_SECTION,
                kind: { name, kind, group: LEGACY_KAGENT_GROUP },
                active: location.pathname === path && new URLSearchParams(location.search).get('apiGroup') === LEGACY_KAGENT_GROUP,
                onSelect: () => navigate(`${path}?apiGroup=${LEGACY_KAGENT_GROUP}`),
              }]
            }),
          ],
        },
      }
    }
    if (!served || checking && feature.support === 'unknown') return undefined
    const count = workspace.data?.counts.findings
    const destination = (id: string, label: string, path: string, kind?: typeof KAGENT_AGENT_KIND) => ({
      id: `kagent-${id}`,
      label,
      section: KAGENT_SIDEBAR_SECTION,
      active: location.pathname === path,
      kind,
      onSelect: () => navigate(path),
    })
    return {
      [AGENTS_SIDEBAR_CATEGORY]: {
        tools: 'kagent',
        icon: Bot,
        count: ready ? (count ? (count.n === 0 && count.lowerBound ? null : count.n) : null) : undefined,
        countLowerBound: ready ? (count?.lowerBound ?? true) : undefined,
        countTitle: ready ? 'Configuration findings; runtime crashes and pool capacity are counted by Agent Substrate.' : undefined,
        destinations: ready
          ? [
              destination('overview', 'Overview', '/kagent'),
              destination('agents', 'Agents', KAGENT_AGENTS_PATH, KAGENT_AGENT_KIND),
              destination('mcpservers', 'MCP servers', '/kagent/mcpservers', {
                name: 'remotemcpservers',
                kind: KAGENT_KINDS.remotemcpservers.kind,
                group: KAGENT_AGENT_KIND.group,
              }),
              destination('models', 'Models', '/kagent/models', {
                name: 'modelconfigs',
                kind: KAGENT_KINDS.modelconfigs.kind,
                group: KAGENT_AGENT_KIND.group,
              }),
            ]
          : [destination('agents', 'Agents', KAGENT_GENERIC_AGENTS_PATH, KAGENT_AGENT_KIND)],
      },
    }
  }, [served, legacyServed, apiResources, ready, feature.support, checking, workspace.data, location.pathname, location.search, navigate])
}
