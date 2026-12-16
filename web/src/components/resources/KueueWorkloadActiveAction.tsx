import { useQuery } from '@tanstack/react-query'
import { Play, Square } from 'lucide-react'
import {
  RESOURCE_ACTION_IDS,
  ReviewedActionDialog,
  Tooltip,
  useReviewedActionSession,
  type ResourceActionAccessResponse,
  type ResourceActionClientAdapter,
} from '@skyhook-io/k8s-ui'
import { accessReasonCopy, isRadarAccessReason } from '@skyhook-io/k8s-ui/utils/access-reason'
import { getApiBase } from '../../api/config'
import { connectionHeaderValue, useCurrentConnectionId } from '../../api/connectionBinding'
import { checkResourceActionAccess } from '../../api/resourceActions'

export interface KueueWorkloadTarget {
  apiVersion?: string
  kind?: string
  metadata?: { uid?: string; name?: string; namespace?: string; deletionTimestamp?: string }
  spec?: { active?: boolean }
  status?: { conditions?: Array<{ type?: string; status?: string }> }
}

export function isKueueWorkloadActionEligible(wl: KueueWorkloadTarget | undefined): boolean {
  if (!wl || wl.kind !== 'Workload' || !wl.apiVersion?.startsWith('kueue.x-k8s.io/')) return false
  const meta = wl.metadata
  if (!meta?.uid?.trim() || !meta.namespace?.trim() || !meta.name?.trim() || meta.deletionTimestamp) return false
  return !wl.status?.conditions?.some((c) => c.type === 'Finished' && c.status === 'True')
}

export const ACCESS_STALE_MS = 15_000

export function kueueWorkloadAccessKey(
  actionId: string,
  namespace: string,
  name: string,
  uid: string,
  base = getApiBase(),
  connection = connectionHeaderValue(base),
) {
  return ['resource-action-access', actionId, base, connection ?? '', namespace, name, uid] as const
}

export function useKueueWorkloadActiveAction(
  workload: KueueWorkloadTarget,
  adapter: ResourceActionClientAdapter,
  enabled = true,
  stopSuccessMessage?: string,
  /** The UID the user reviewed. The run binds it, while the session follows
   *  the current object so a refusal because it was replaced stays on screen. */
  boundUid?: string,
) {
  const apiBase = getApiBase()
  const headerConnectionId = useCurrentConnectionId(apiBase)
  const connectionId = adapter.getConnectionId ? adapter.getConnectionId() : headerConnectionId
  const namespace = workload.metadata?.namespace?.trim() ?? ''
  const name = workload.metadata?.name?.trim() ?? ''
  const currentUid = workload.metadata?.uid?.trim() ?? ''
  const replaced = !!boundUid && !!currentUid && currentUid !== boundUid
  const uid = boundUid || currentUid
  // Kueue defaults an omitted spec.active to true.
  const stopping = workload.spec?.active !== false
  const actionId = stopping ? RESOURCE_ACTION_IDS.kueueWorkloadStop : RESOURCE_ACTION_IDS.kueueWorkloadResume
  const supported = adapter.support === 'supported' && adapter.supportsAction(actionId)
  const queryEnabled = enabled && supported && !replaced && isKueueWorkloadActionEligible(workload)

  const access = useQuery({
    queryKey: kueueWorkloadAccessKey(actionId, namespace, name, uid, apiBase, connectionId),
    queryFn: ({ signal }) => checkResourceActionAccess(actionId, { namespace, name }, { apiBase, connectionId, signal }),
    enabled: queryEnabled,
    staleTime: ACCESS_STALE_MS,
    retry: false,
  })
  const canOffer = queryEnabled && access.data?.access === 'allowed'
  // Set when Radar, not the person's own permissions, refuses the action.
  const blockedReason = queryEnabled ? radarRefusalCopy(access.data) : undefined

  const locator = enabled && namespace && name ? JSON.stringify([connectionId ?? '', adapter.context ?? '', namespace, name]) : null
  const identity = locator && currentUid ? JSON.stringify([connectionId ?? '', adapter.context ?? '', namespace, name, currentUid]) : null
  const session = useReviewedActionSession(adapter, identity, locator)
  const slot = stopping ? 'stop' : 'resume'

  const openDialog = () => {
    if (!identity || replaced || blockedReason) return
    session.start({
      slot,
      identity,
      actionId,
      kind: 'workloads',
      subjectKind: 'Workload',
      namespace,
      name,
      uid,
      successMessage: stopping && stopSuccessMessage ? () => stopSuccessMessage : undefined,
      title: stopping ? `Stop Workload ${name}` : `Resume Workload ${name}`,
      fallbackEffect: stopping
        ? 'Deactivates this Kueue Workload. If it is admitted, Kueue evicts it and its pods stop; it stays out of the queue until resumed.'
        : 'Reactivates this Kueue Workload so Kueue can queue and admit it again. Admission can start its pods right away and, under its ClusterQueue preemption rules, evict other Workloads.',
      confirmLabel: stopping ? 'Stop' : 'Resume',
      pendingLabel: stopping ? 'Stopping…' : 'Resuming…',
      disruptive: stopping,
    })
  }

  return {
    stopping,
    checking: queryEnabled && access.isPending,
    access: access.data?.access,
    blockedReason,
    recheckAccess: () => {
      if (queryEnabled && (access.isError || Date.now() - access.dataUpdatedAt >= ACCESS_STALE_MS)) void access.refetch()
    },
    canOffer,
    busy: session.isBusy(slot),
    openDialog,
    dialog: <ReviewedActionDialog session={session} adapter={adapter} />,
    dialogOpen: !!session.draft,
  }
}

/** Copy for a refusal that comes from Radar; undefined when allowed or when the person's own permissions deny it. */
export function radarRefusalCopy(answer: ResourceActionAccessResponse | undefined): string | undefined {
  return answer?.access === 'denied' && isRadarAccessReason(answer.reasonCode) ? accessReasonCopy(answer.reasonCode) : undefined
}

export function KueueWorkloadActiveAction({ workload, adapter, enabled = true }: {
  workload: KueueWorkloadTarget
  adapter: ResourceActionClientAdapter
  enabled?: boolean
}) {
  const action = useKueueWorkloadActiveAction(workload, adapter, enabled)
  if (!action.dialogOpen && !action.canOffer && !action.blockedReason) return null
  const Icon = action.stopping ? Square : Play
  const label = action.stopping ? 'Stop' : 'Resume'

  return (
    <>
      {action.blockedReason && (
        <Tooltip content={action.blockedReason}>
          <button
            type="button"
            disabled
            aria-label={`Can't ${label.toLowerCase()}: ${action.blockedReason}`}
            className="btn-secondary flex items-center gap-1.5 rounded-lg px-3 py-1.5 text-xs font-medium"
          >
            <Icon className="h-3.5 w-3.5" />
            {label}
          </button>
        </Tooltip>
      )}
      {action.canOffer && (
        <button
          type="button"
          onClick={action.openDialog}
          disabled={action.busy}
          aria-busy={action.busy}
          className="btn-secondary flex items-center gap-1.5 rounded-lg px-3 py-1.5 text-xs font-medium"
        >
          <Icon className="h-3.5 w-3.5" />
          {label}
        </button>
      )}
      {action.dialog}
    </>
  )
}
