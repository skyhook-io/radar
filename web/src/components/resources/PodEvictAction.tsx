import { useQuery } from '@tanstack/react-query'
import { LogOut } from 'lucide-react'
import {
  RESOURCE_ACTION_IDS,
  ReviewedActionDialog,
  useReviewedActionSession,
  type ResourceActionClientAdapter,
} from '@skyhook-io/k8s-ui'
import { getApiBase } from '../../api/config'
import { connectionHeaderValue, useCurrentConnectionId } from '../../api/connectionBinding'
import { checkResourceActionAccess } from '../../api/resourceActions'

const POD_EVICT_ID = RESOURCE_ACTION_IDS.podEvict
const ACCEPTANCE_NOTE =
  'API acceptance only confirms Kubernetes accepted the eviction request; termination and controller follow-up happen separately.'

/** Exact D4 access verdict at the wiring boundary (`core/Pod/evict/access`). Fails closed unless `'allowed'`. */
export type PodEvictAccess = 'allowed' | 'denied' | 'unknown' | 'pending'

export interface PodEvictTarget {
  apiVersion?: string
  kind?: string
  metadata?: {
    uid?: string
    name?: string
    namespace?: string
    deletionTimestamp?: string
    annotations?: Record<string, string>
    ownerReferences?: Array<{ kind?: string; name?: string; controller?: boolean }>
  }
  spec?: { nodeName?: string; volumes?: Array<{ emptyDir?: unknown }> }
  status?: { phase?: string }
}

export interface PodEvictActionProps {
  pod: PodEvictTarget
  adapter: ResourceActionClientAdapter
  /** Optional pre-resolved exact D4 access verdict; when omitted, queries `core/Pod/evict/access` for this connection + UID. */
  access?: PodEvictAccess
  enabled?: boolean
}

/** Client eligibility mirror of `k8score.AssessPodEviction`; live D4 preview remains authoritative. */
export function isPodEvictEligible(pod: PodEvictTarget | undefined): boolean {
  if (!pod || pod.apiVersion !== 'v1' || pod.kind !== 'Pod') return false
  const meta = pod.metadata
  if (!meta?.uid?.trim() || !meta.namespace?.trim() || !meta.name?.trim()) return false
  if (meta.deletionTimestamp) return false
  if (pod.status?.phase === 'Succeeded' || pod.status?.phase === 'Failed') return false
  if (meta.annotations?.['kubernetes.io/config.mirror']) return false
  if (!meta.ownerReferences?.some((ref) => ref.controller === true)) return false
  return !pod.spec?.volumes?.some((v) => v.emptyDir !== undefined)
}

export function podEvictAccessKey(
  namespace: string,
  name: string,
  uid: string,
  base = getApiBase(),
  connection = connectionHeaderValue(base),
) {
  return ['resource-action-access', POD_EVICT_ID, base, connection ?? '', namespace, name, uid] as const
}

export function usePodEvictAccess(
  pod: PodEvictTarget | undefined,
  adapter: ResourceActionClientAdapter,
  enabled = true,
): PodEvictAccess {
  const apiBase = getApiBase()
  const headerConnectionId = useCurrentConnectionId(apiBase)
  const connectionId = adapter.getConnectionId ? adapter.getConnectionId() : headerConnectionId
  const namespace = pod?.metadata?.namespace?.trim() ?? ''
  const name = pod?.metadata?.name?.trim() ?? ''
  const uid = pod?.metadata?.uid?.trim() ?? ''
  const supported = adapter.support === 'supported' && adapter.supportsAction(POD_EVICT_ID)
  const queryEnabled = enabled && supported && isPodEvictEligible(pod)

  const query = useQuery<Exclude<PodEvictAccess, 'pending'>>({
    queryKey: podEvictAccessKey(namespace, name, uid, apiBase, connectionId),
    queryFn: async ({ signal }) => {
      const resp = await checkResourceActionAccess(
        POD_EVICT_ID,
        { namespace, name },
        { apiBase, connectionId, signal },
      )
      return resp.access
    },
    enabled: queryEnabled,
    staleTime: 15_000,
    retry: false,
    refetchOnWindowFocus: true,
  })

  if (!queryEnabled) return 'denied'
  if (query.isPending) return 'pending'
  if (query.isError) return 'unknown'
  return query.data ?? 'unknown'
}

export function PodEvictAction({ pod, adapter, access, enabled = true }: PodEvictActionProps) {
  const apiBase = getApiBase()
  const headerConnectionId = useCurrentConnectionId(apiBase)
  const currentConnectionId = adapter.getConnectionId ? adapter.getConnectionId() : headerConnectionId

  const namespace = pod.metadata?.namespace?.trim() ?? ''
  const name = pod.metadata?.name?.trim() ?? ''
  const podUID = pod.metadata?.uid?.trim() ?? ''
  const supported = adapter.support === 'supported' && adapter.supportsAction(POD_EVICT_ID)
  const queriedAccess = usePodEvictAccess(pod, adapter, enabled && access === undefined)
  const effectiveAccess = access ?? queriedAccess
  const canOffer = enabled && supported && effectiveAccess === 'allowed' && isPodEvictEligible(pod)

  const activeLocator =
    enabled && namespace && name
      ? JSON.stringify([currentConnectionId ?? '', adapter.context ?? '', namespace, name])
      : null
  const activeIdentity =
    activeLocator && podUID
      ? JSON.stringify([currentConnectionId ?? '', adapter.context ?? '', namespace, name, podUID])
      : null
  const session = useReviewedActionSession(adapter, activeIdentity, activeLocator)

  const openDialog = () => {
    if (!activeIdentity) return
    session.start({
      slot: 'evict',
      identity: activeIdentity,
      actionId: POD_EVICT_ID,
      kind: 'pods',
      subjectKind: 'Pod',
      namespace,
      name,
      uid: podUID,
      title: 'Evict Pod',
      fallbackEffect: `Review eviction for Pod ${namespace}/${name}. Eviction can interrupt the workload, and its controller determines what happens next.`,
      confirmLabel: 'Evict Pod',
      pendingLabel: 'Evicting…',
      disruptive: true,
      autoExecuteIfClean: false,
    })
  }

  if (!session.draft && !canOffer) return null

  return (
    <>
      {canOffer && (
        <button
          type="button"
          onClick={openDialog}
          disabled={session.isBusy('evict')}
          aria-busy={session.isBusy('evict')}
          className="btn-secondary flex items-center gap-1.5 rounded-lg px-3 py-1.5 text-xs font-medium"
        >
          <LogOut className="h-3.5 w-3.5" />
          Evict Pod
        </button>
      )}
      <ReviewedActionDialog
        session={session}
        adapter={adapter}
        notes={session.draft?.preview ? [ACCEPTANCE_NOTE] : undefined}
      />
    </>
  )
}
