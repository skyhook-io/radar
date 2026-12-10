import { useQuery } from '@tanstack/react-query'
import { Play, Square } from 'lucide-react'
import {
  RESOURCE_ACTION_IDS,
  ReviewedActionDialog,
  useReviewedActionSession,
  type ResourceActionClientAdapter,
} from '@skyhook-io/k8s-ui'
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

export function KueueWorkloadActiveAction({ workload, adapter, enabled = true }: {
  workload: KueueWorkloadTarget
  adapter: ResourceActionClientAdapter
  enabled?: boolean
}) {
  const apiBase = getApiBase()
  const headerConnectionId = useCurrentConnectionId(apiBase)
  const connectionId = adapter.getConnectionId ? adapter.getConnectionId() : headerConnectionId
  const namespace = workload.metadata?.namespace?.trim() ?? ''
  const name = workload.metadata?.name?.trim() ?? ''
  const uid = workload.metadata?.uid?.trim() ?? ''
  // Kueue defaults an omitted spec.active to true.
  const stopping = workload.spec?.active !== false
  const actionId = stopping ? RESOURCE_ACTION_IDS.kueueWorkloadStop : RESOURCE_ACTION_IDS.kueueWorkloadResume
  const supported = adapter.support === 'supported' && adapter.supportsAction(actionId)
  const queryEnabled = enabled && supported && isKueueWorkloadActionEligible(workload)

  const access = useQuery({
    queryKey: kueueWorkloadAccessKey(actionId, namespace, name, uid, apiBase, connectionId),
    queryFn: async ({ signal }) => (await checkResourceActionAccess(actionId, { namespace, name }, { apiBase, connectionId, signal })).access,
    enabled: queryEnabled,
    staleTime: 15_000,
    retry: false,
  })
  const canOffer = queryEnabled && access.data === 'allowed'

  const locator = enabled && namespace && name ? JSON.stringify([connectionId ?? '', adapter.context ?? '', namespace, name]) : null
  const identity = locator && uid ? JSON.stringify([connectionId ?? '', adapter.context ?? '', namespace, name, uid]) : null
  const session = useReviewedActionSession(adapter, identity, locator)
  const slot = stopping ? 'stop' : 'resume'

  const openDialog = () => {
    if (!identity) return
    session.start({
      slot,
      identity,
      actionId,
      kind: 'workloads',
      subjectKind: 'Workload',
      namespace,
      name,
      uid,
      title: stopping ? `Stop Workload ${name}` : `Resume Workload ${name}`,
      fallbackEffect: stopping
        ? 'Deactivates this Kueue Workload. If it is admitted, Kueue evicts it and its pods stop; it stays out of the queue until resumed.'
        : 'Reactivates this Kueue Workload so Kueue can queue and admit it again. Admission can start its pods right away and, under its ClusterQueue preemption rules, evict other Workloads.',
      confirmLabel: stopping ? 'Stop' : 'Resume',
      pendingLabel: stopping ? 'Stopping…' : 'Resuming…',
      disruptive: stopping,
    })
  }

  if (!session.draft && !canOffer) return null
  const Icon = stopping ? Square : Play

  return (
    <>
      {canOffer && (
        <button
          type="button"
          onClick={openDialog}
          disabled={session.isBusy(slot)}
          aria-busy={session.isBusy(slot)}
          className="btn-secondary flex items-center gap-1.5 rounded-lg px-3 py-1.5 text-xs font-medium"
        >
          <Icon className="h-3.5 w-3.5" />
          {stopping ? 'Stop' : 'Resume'}
        </button>
      )}
      <ReviewedActionDialog session={session} adapter={adapter} />
    </>
  )
}
