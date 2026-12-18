import { Suspense } from 'react'
import { Badge, PaneLoader } from '@skyhook-io/k8s-ui'
import { healthToSeverity } from '@skyhook-io/k8s-ui/utils/badge-colors'
import { readKagent } from '@skyhook-io/k8s-ui/components/resources/resource-utils-kagent'
import type { ResourceHost } from '../../integrations/resourceHost'
import { lazyNamed } from '../../utils/lazyNamed'
import { DrawerTrailBack } from '../workspace/DrawerTrailBack'
import { KagentAgentRenderer } from './KagentAgentRenderer'
import { mcpStatus, modelStatus } from './status'
import { changeText, revisionText } from './shared'
import { KAGENT_GROUP, KAGENT_KINDS, kagentPath } from './routes'

const LazyKagentResourceSummary = lazyNamed(() => import('./KagentPages'), 'KagentResourceSummary')

export const kagentResourceHost: ResourceHost = {
  id: 'kagent',
  feature: 'kagentWorkspace',
  waitForFeature: true,
  renderers: { KagentAgentRenderer },
  resources: Object.keys(KAGENT_KINDS).map((name) => ({ name, group: KAGENT_GROUP })),
  detailOwnership: ['summary', 'destination'],
  expandedPath: (resource, context, tab) => {
    const plural = Object.keys(KAGENT_KINDS).find(
      (p) => p === resource.kind || KAGENT_KINDS[p as keyof typeof KAGENT_KINDS].kind === resource.kind,
    )
    if (!plural) return null
    const path = kagentPath({ ...resource, kind: KAGENT_KINDS[plural as keyof typeof KAGENT_KINDS].kind, group: KAGENT_GROUP }, context)
    return path && tab ? `${path}${path.includes('?') ? '&' : '?'}tab=${tab}` : path
  },
  detailRedirect: (resource, params) => {
    const plural = Object.keys(KAGENT_KINDS).find(
      (p) => p === resource.kind || KAGENT_KINDS[p as keyof typeof KAGENT_KINDS].kind === resource.kind,
    )
    if (!plural) return null
    const path = kagentPath({ ...resource, kind: KAGENT_KINDS[plural as keyof typeof KAGENT_KINDS].kind, group: KAGENT_GROUP })!
    const search = new URLSearchParams(params)
    search.delete('apiGroup')
    return `${path}${search.size ? `?${search}` : ''}`
  },
  detailSlots: () => ({
    renderStatusBadge: (resource) => {
      const r = readKagent(resource)
      if (!r) return null
      const label =
        resource.kind === 'Agent'
          ? `Latest change ${r.state === 'ready' ? 'prepared' : changeText(r.state === 'stale' ? 'notProcessed' : r.state).toLowerCase()}`
          : resource.kind === 'ModelConfig'
            ? modelStatus(r)
            : resource.kind === 'RemoteMCPServer'
              ? mcpStatus(r)
              : r.text
      return <><Badge severity={healthToSeverity(r.tone)}>{label}</Badge>{resource.kind === 'Agent' && <Badge tone="structural">New sessions {resource.status?.latestSuccessfulRevision ? `revision ${revisionText(resource.status.latestSuccessfulRevision)}` : 'none prepared'}</Badge>}</>
    },
    renderSummary: (props) => (
      <Suspense fallback={<PaneLoader label="Loading summary…" className="h-40" />}>
        <LazyKagentResourceSummary resource={props.resource} onNavigate={props.onNavigate} />
      </Suspense>
    ),
  }),
  drawerNavigation: {
    ownsPath: (path) => path === '/kagent' || path.startsWith('/kagent/'),
    Component: ({ resource }) => (
      <DrawerTrailBack
        resource={resource}
        pathPrefix="/kagent"
        kindLabel={(plural) => KAGENT_KINDS[plural as keyof typeof KAGENT_KINDS]?.kind}
      />
    ),
  },
}
