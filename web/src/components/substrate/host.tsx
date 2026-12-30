import type { DetailSlots, HostResource, ResourceHost } from '../../integrations/resourceHost'
import { PoolDiagnose, PoolDrawerActions, PoolHeaderBadge, SubstratePoolSummary } from './SubstratePoolSummary'
import type { SelectedResource } from '../../types'
import { kindToPluralWithGroup } from '../../utils/navigation'
import { DrawerTrailBack } from '../workspace/DrawerTrailBack'
import {
  SUBSTRATE_GROUP,
  SUBSTRATE_PATH,
  SUBSTRATE_WORKERPOOL_KIND,
  substratePoolPath,
} from './routes'

const KIND_BY_PLURAL: Record<string, string> = { workerpools: 'WorkerPool', pods: 'Pod', nodes: 'Node' }

function SubstrateDrawerTrailBack({ resource }: { resource: SelectedResource }) {
  return <DrawerTrailBack resource={resource} pathPrefix={SUBSTRATE_PATH} kindLabel={(plural) => KIND_BY_PLURAL[plural]} />
}

function isWorkerPool(resource: HostResource): boolean {
  return resource.group === SUBSTRATE_GROUP && kindToPluralWithGroup(resource.kind, resource.group) === SUBSTRATE_WORKERPOOL_KIND.name
}

export const substrateResourceHost: ResourceHost = {
  id: 'substrate',
  feature: 'substrateWorkspace',
  drawerNavigation: {
    ownsPath: (pathname) => pathname === SUBSTRATE_PATH || pathname.startsWith(`${SUBSTRATE_PATH}/`),
    Component: SubstrateDrawerTrailBack,
  },
  resources: [{ name: SUBSTRATE_WORKERPOOL_KIND.name, group: SUBSTRATE_GROUP }],
  // A WorkerPool has a page of its own in the workspace: "Open full view" and
  // links to the generic detail land there.
  expandedPath: (resource, context, tab) => (isWorkerPool(resource) ? substratePoolPath({ namespace: resource.namespace, name: resource.name }, context, tab) : null),
  detailRedirect: (resource, search) => {
    if (!isWorkerPool(resource)) return null
    const params = new URLSearchParams(search)
    params.delete('apiGroup')
    const base = substratePoolPath({ namespace: resource.namespace, name: resource.name })
    const qs = params.toString()
    return qs ? `${base}?${qs}` : base
  },
  detailOwnership: ['summary', 'destination'],
  diagnoseAction: (render) => render ? (context) => isWorkerPool({ kind: context.kind, group: context.group ?? '', namespace: context.namespace, name: context.name })
    ? <PoolDiagnose render={render} context={context} />
    : render(context) : undefined,
  detailSlots: (resource): DetailSlots => (isWorkerPool(resource)
    ? {
        renderSummary: ({ namespace, name, resource: data, context, onNavigate }) => <SubstratePoolSummary namespace={namespace} name={name} resource={data} context={context} onNavigate={onNavigate} />,
        renderStatusBadge: (data: any) => <PoolHeaderBadge resource={data} />,
        renderHeaderActions: ({ resource: data, context }) => (context === 'drawer' ? <PoolDrawerActions resource={data} /> : null),
      }
    : {}),
}
