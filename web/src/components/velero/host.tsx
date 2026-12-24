import { Suspense } from 'react'
import { isApiGroup, PaneLoader } from '@skyhook-io/k8s-ui'
import type { DetailSlots, HostResource, ResourceHost } from '../../integrations/resourceHost'
import type { SelectedResource } from '../../types'
import { lazyNamed } from '../../utils/lazyNamed'
import { DrawerTrailBack } from '../workspace/DrawerTrailBack'
import { VeleroBSLRenderer } from '../resources/renderers/VeleroBSLRenderer'
import { VeleroBackupRenderer } from '../resources/renderers/VeleroBackupRenderer'
import { VeleroRestoreRenderer } from '../resources/renderers/VeleroRestoreRenderer'
import { VELERO_DETAIL_KINDS, VELERO_GROUP as VELERO_GROUP_NAME, VELERO_BACKUP_KIND, VELERO_SCHEDULE_KIND, veleroDetailKindFor, veleroDetailPath } from './routes'
import { VeleroDeleteBackup } from './VeleroDeleteBackup'
import { VeleroBackupNow } from './VeleroBackupNow'
import { VeleroSchedulePause } from './VeleroSchedulePause'
import { VeleroScheduleDiagnose, VeleroScheduleStatusBadge } from './VeleroScheduleStatusBadge'
import { VeleroRunIssueMessages } from './VeleroRunMessagesHost'
import { kindToPluralWithGroup } from '../../utils/navigation'

const LazyVeleroSummarySlot = lazyNamed(() => import('./VeleroPages'), 'VeleroSummarySlot')

const KIND_BY_PLURAL: Record<string, string> = {
  backups: 'Backup',
  restores: 'Restore',
  schedules: 'Schedule',
  backupstoragelocations: 'BackupStorageLocation',
  backuprepositories: 'BackupRepository',
  volumesnapshotlocations: 'VolumeSnapshotLocation',
}

function VeleroDrawerTrailBack({ resource }: { resource: SelectedResource }) {
  return <DrawerTrailBack resource={resource} pathPrefix="/velero" kindLabel={(plural) => KIND_BY_PLURAL[plural]} />
}

function detailKind(resource: HostResource): string | null {
  return veleroDetailKindFor(kindToPluralWithGroup(resource.kind, resource.group ?? ''), resource.group)
}

export const veleroResourceHost: ResourceHost = {
  id: 'velero',
  feature: 'veleroWorkspace',
  renderers: { VeleroBSLRenderer, VeleroBackupRenderer, VeleroRestoreRenderer },
  drawerNavigation: {
    ownsPath: (pathname) => pathname === '/velero' || pathname.startsWith('/velero/'),
    Component: VeleroDrawerTrailBack,
  },
  resources: Object.keys(VELERO_DETAIL_KINDS).map((name) => ({ name, group: VELERO_GROUP_NAME })),
  // Each of these kinds has a page of its own (/velero/<plural>/<ns>/<name>):
  // "Open full view" and links to the generic detail land there.
  expandedPath: (resource, context, tab) => {
    const plural = detailKind(resource)
    return plural ? veleroDetailPath({ plural, namespace: resource.namespace, name: resource.name }, context, tab) : null
  },
  detailRedirect: (resource, search) => {
    const plural = detailKind(resource)
    if (!plural) return null
    const params = new URLSearchParams(search)
    params.delete('apiGroup')
    const base = veleroDetailPath({ plural, namespace: resource.namespace, name: resource.name })
    const qs = params.toString()
    return qs ? `${base}?${qs}` : base
  },
  detailOwnership: ['summary', 'destination'],
  diagnoseAction: (render) => render ? (context) => context.kind === VELERO_SCHEDULE_KIND.kind && context.group === VELERO_GROUP_NAME
    ? <VeleroScheduleDiagnose render={render} context={context} />
    : render(context) : undefined,
  // The composed Overview, on the page and in the drawer (the renderer is
  // Spec & status); a backup's Delete backup; and a schedule's header: its
  // reading as the status chip, and Back up now and Pause/Resume in the action
  // row with every resource's actions.
  detailSlots: (resource): DetailSlots => {
    const summary: DetailSlots = {
      renderSummary: (props) => {
        if (!props.resource || !VELERO_DETAIL_KINDS[props.apiKind]) return null
        return (
          <Suspense fallback={<PaneLoader label="Loading summary…" className="h-40" />}>
            <LazyVeleroSummarySlot {...props} />
          </Suspense>
        )
      },
    }
    if (detailKind(resource) === VELERO_BACKUP_KIND.name) return {
      ...summary,
      renderHeaderActions: ({ resource: data }) => isApiGroup(data?.apiVersion, VELERO_GROUP_NAME) ? <VeleroDeleteBackup backup={data} /> : null,
    }
    if (kindToPluralWithGroup(resource.kind, resource.group ?? VELERO_GROUP_NAME) !== VELERO_SCHEDULE_KIND.name) return summary
    return {
      ...summary,
      renderStatusBadge: (data: any) => <VeleroScheduleStatusBadge resource={data} />,
      renderHeaderActions: ({ resource: data, onNavigate }) =>
        isApiGroup(data?.apiVersion, VELERO_GROUP_NAME) ? (
          <>
            <VeleroBackupNow schedule={data} onNavigate={onNavigate} />
            <VeleroSchedulePause schedule={data} />
          </>
        ) : null,
    }
  },
  // A failed run's messages are what is wrong with it.
  issueDetail: (props) => <VeleroRunIssueMessages {...props} />,
}
