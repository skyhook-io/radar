import { useQuery } from '@tanstack/react-query'
import { RefreshCw } from 'lucide-react'
import {
  RESOURCE_ACTION_IDS,
  ReviewedActionDialog,
  Tooltip,
  getExternalSecretSyncNoEffectReason,
  isApiGroup,
  objectActionClass,
  useReviewedActionSession,
} from '@skyhook-io/k8s-ui'
import { getApiBase } from '../../api/config'
import { useCurrentConnectionId } from '../../api/connectionBinding'
import { checkResourceActionAccess, useResourceActionAdapter } from '../../api/resourceActions'
import { ACCESS_STALE_MS, radarRefusalCopy } from '../resources/KueueWorkloadActiveAction'

function controllerOf(resource: any, kind: string): { name: string } | undefined {
  return (resource.metadata?.ownerReferences ?? []).find((owner: any) =>
    owner.controller && owner.kind === kind && isApiGroup(owner.apiVersion, 'external-secrets.io'))
}

const SYNC_KINDS = {
  ExternalSecret: {
    actionId: RESOURCE_ACTION_IDS.externalSecretSync,
    plural: 'externalsecrets',
    fallbackEffect: 'Asks the operator to read the provider now and update the Secret.',
    // This only reads the provider, so it runs on one click unless the preview
    // has a warning.
    autoExecuteIfClean: true,
    noEffectReason: getExternalSecretSyncNoEffectReason,
    // The ClusterExternalSecret puts the object back as it was at once. The
    // operator's status write then loses to that one, and a busy operator may
    // not see the request at all.
    hint: (resource: any): string | null => {
      const owner = controllerOf(resource, 'ClusterExternalSecret')
      return owner ? `ClusterExternalSecret ${owner.name} manages this object and removes the request at once. The sync usually still runs, but Last Sync may not change.` : null
    },
  },
  PushSecret: {
    actionId: RESOURCE_ACTION_IDS.pushSecretSync,
    plural: 'pushsecrets',
    fallbackEffect: 'Asks the operator to write to the provider now.',
    autoExecuteIfClean: false,
    noEffectReason: () => null,
    // The ClusterPushSecret removes the request at once, and the operator treats
    // that as one more change to the object.
    hint: (resource: any): string | null => {
      const owner = controllerOf(resource, 'ClusterPushSecret')
      return owner ? `ClusterPushSecret ${owner.name} manages this object and removes the request at once, so the operator may push twice.` : null
    },
  },
}

export function SyncNowAction({ resource, kind }: { resource: any; kind: keyof typeof SYNC_KINDS }) {
  const config = SYNC_KINDS[kind]
  const adapter = useResourceActionAdapter()
  const apiBase = getApiBase()
  const connectionId = useCurrentConnectionId(apiBase)
  const namespace: string = resource.metadata?.namespace ?? ''
  const name: string = resource.metadata?.name ?? ''
  const uid: string = resource.metadata?.uid ?? ''
  const enabled =
    adapter.support === 'supported' && adapter.supportsAction(config.actionId) &&
    !!namespace && !!name && !!uid && !resource.metadata?.deletionTimestamp

  const access = useQuery({
    queryKey: ['resource-action-access', config.actionId, apiBase, connectionId ?? '', namespace, name, uid],
    queryFn: ({ signal }) => checkResourceActionAccess(config.actionId, { namespace, name }, { apiBase, connectionId, signal }),
    enabled,
    staleTime: ACCESS_STALE_MS,
    retry: false,
  })
  const radarRefusal = enabled ? radarRefusalCopy(access.data) : undefined
  const offered = enabled && (access.data?.access === 'allowed' || !!radarRefusal)
  const disabledReason = radarRefusal ?? config.noEffectReason(resource)
  const tooltip = disabledReason ?? config.hint(resource)

  const locator = JSON.stringify([connectionId ?? '', adapter.context ?? '', config.actionId, namespace, name])
  const identity = JSON.stringify([connectionId ?? '', adapter.context ?? '', config.actionId, namespace, name, uid])
  const session = useReviewedActionSession(adapter, identity, locator)
  const busy = session.isBusy()

  const request = () => session.start({
    identity,
    actionId: config.actionId,
    kind: config.plural,
    subjectKind: kind,
    namespace,
    name,
    uid,
    title: `Sync ${kind} ${name}`,
    fallbackEffect: config.fallbackEffect,
    confirmLabel: 'Sync now',
    pendingLabel: 'Requesting…',
    autoExecuteIfClean: config.autoExecuteIfClean,
  })

  if (!offered && !session.draft) return null

  const button = (
    <button
      type="button"
      onClick={request}
      disabled={busy || !!disabledReason}
      aria-busy={busy}
      aria-label={disabledReason ? `Can't sync now: ${disabledReason}` : undefined}
      className={objectActionClass('write')}
    >
      <RefreshCw className={busy ? 'h-3.5 w-3.5 animate-spin' : 'h-3.5 w-3.5'} />
      {busy ? 'Requesting…' : 'Sync now'}
    </button>
  )
  return (
    <>
      {offered && (tooltip ? <Tooltip content={tooltip}><span className="inline-flex">{button}</span></Tooltip> : button)}
      <ReviewedActionDialog session={session} adapter={adapter} />
    </>
  )
}
