import { Suspense } from 'react'
import { useRadarFeature } from '../../api/client'
import { isApiGroup, PaneLoader } from '@skyhook-io/k8s-ui'
import type { RenderDiagnoseAction } from '../../context/DiagnoseCustomization'
import { lazyNamed } from '../../utils/lazyNamed'
import { CNPGDrawerTrailBack } from './CNPGDrawerTrail'
import { CNPGInvestigationAction } from './CNPGClusterTabs'
import { renderCNPGHeaderActions } from './actions/renderCNPGHeaderActions'
import { CNPG_CLUSTER_KIND, CNPG_DETAIL_KINDS, cnpgDetailKindFor, cnpgDetailPath, hasCNPGSummary } from './routes'
import type { DetailSlots, HostResource, ResourceHost } from '../../integrations/resourceHost'
import { kindToPluralWithGroup } from '../../utils/navigation'
import { CNPGObjectStoreRenderer } from '../resources/renderers/CNPGObjectStoreRenderer'
import { CNPGClusterRenderer } from '../resources/renderers/CNPGClusterRenderer'
import { CNPGImageCatalogRenderer } from '../resources/renderers/CNPGImageCatalogRenderer'
import {
  CNPGDatabaseRenderer,
  CNPGPublicationRenderer,
  CNPGSubscriptionRenderer,
} from '../resources/renderers/CNPGDeclarativeRenderer'

const LazyCNPGSummarySlot = lazyNamed(() => import('./CNPGSummaryHost'), 'CNPGSummarySlot')
const LazyCNPGClusterLogs = lazyNamed(() => import('./CNPGClusterLogs'), 'CNPGClusterLogs')

export const cnpgHost = {
  clusterKind: CNPG_CLUSTER_KIND,

  expandedPath(resource: HostResource, context?: string, tab?: 'yaml'): string | null {
    const plural = cnpgDetailKindFor(kindToPluralWithGroup(resource.kind, resource.group ?? ''), resource.group)
    return plural ? cnpgDetailPath({ plural, namespace: resource.namespace, name: resource.name }, context, tab) : null
  },

  detailRedirect(resource: HostResource, search: URLSearchParams): string | null {
    const plural = cnpgDetailKindFor(kindToPluralWithGroup(resource.kind, resource.group ?? ''), resource.group)
    if (!plural) return null
    const params = new URLSearchParams(search)
    params.delete('apiGroup')
    const base = cnpgDetailPath({ plural, namespace: resource.namespace, name: resource.name })
    const qs = params.toString()
    return qs ? `${base}?${qs}` : base
  },

  detailSlots(namespace: string, name: string, group?: string): DetailSlots {
    return {
      renderHeaderActions: ({ resource, context, onNavigate }) => renderCNPGHeaderActions({ resource, namespace, name, compact: context === 'drawer', onNavigate }),
      renderSummary: (props) => {
        if (!hasCNPGSummary(props.resource, group)) return null
        return (
          <Suspense fallback={<PaneLoader label="Loading summary…" className="h-40" />}>
            <LazyCNPGSummarySlot {...props} group={group} />
          </Suspense>
        )
      },
    }
  },

  diagnoseAction(render: RenderDiagnoseAction | undefined): RenderDiagnoseAction | undefined {
    return render ? (context) => context.kind === 'Cluster' && context.group === 'postgresql.cnpg.io'
      ? <CNPGDiagnoseForServer render={render} context={context} />
      : render(context) : undefined
  },

  logs(kind: string, resource: { apiVersion?: string } | null | undefined, namespace: string, name: string) {
    if (kind !== 'Cluster' || !isApiGroup(resource?.apiVersion, 'postgresql.cnpg.io')) return null
    return (
      <Suspense fallback={<PaneLoader label="Loading…" className="flex-1" />}>
        <LazyCNPGClusterLogs namespace={namespace} name={name} />
      </Suspense>
    )
  },
}

function CNPGDiagnoseForServer({ render, context }: { render: RenderDiagnoseAction; context: Parameters<RenderDiagnoseAction>[0] }) {
  const { support } = useRadarFeature('cnpgWorkspace')
  return support === 'supported'
    ? <CNPGInvestigationAction namespace={context.namespace} name={context.name} render={render} context={context} />
    : render(context)
}

export const cnpgResourceHost: ResourceHost = {
  id: 'cnpg',
  renderers: {
    CNPGObjectStoreRenderer, CNPGClusterRenderer, CNPGDatabaseRenderer,
    CNPGPublicationRenderer, CNPGSubscriptionRenderer, CNPGImageCatalogRenderer,
  },
  resources: Object.entries(CNPG_DETAIL_KINDS).map(([name, kind]) => ({ name, group: kind.group })),
  feature: 'cnpgWorkspace',
  expandedPath: cnpgHost.expandedPath,
  detailRedirect: cnpgHost.detailRedirect,
  detailOwnership: ['summary', 'destination', 'logs'],
  detailSlots: resource => cnpgHost.detailSlots(resource.namespace, resource.name, resource.group),
  diagnoseAction: cnpgHost.diagnoseAction,
  logs: (resource, data) => kindToPluralWithGroup(resource.kind, resource.group ?? '') === 'clusters' ? cnpgHost.logs('Cluster', data, resource.namespace, resource.name) : null,
  drawerNavigation: {
    ownsPath: pathname => pathname === '/cnpg' || pathname.startsWith('/cnpg/'),
    Component: CNPGDrawerTrailBack,
  },
}
