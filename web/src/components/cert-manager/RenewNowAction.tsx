import { useQuery } from '@tanstack/react-query'
import { RefreshCw } from 'lucide-react'
import {
  RESOURCE_ACTION_IDS,
  ReviewedActionDialog,
  Tooltip,
  isCertificateIssuing,
  objectActionClass,
  useReviewedActionSession,
} from '@skyhook-io/k8s-ui'
import { getApiBase } from '../../api/config'
import { useCurrentConnectionId } from '../../api/connectionBinding'
import { checkResourceActionAccess, useResourceActionAdapter } from '../../api/resourceActions'
import { ACCESS_STALE_MS, radarRefusalCopy } from '../resources/KueueWorkloadActiveAction'

const ACTION_ID = RESOURCE_ACTION_IDS.certificateRenew

export function RenewNowAction({ certificate }: { certificate: any }) {
  const adapter = useResourceActionAdapter()
  const apiBase = getApiBase()
  const connectionId = useCurrentConnectionId(apiBase)
  const namespace: string = certificate.metadata?.namespace ?? ''
  const name: string = certificate.metadata?.name ?? ''
  const uid: string = certificate.metadata?.uid ?? ''
  const enabled =
    adapter.support === 'supported' && adapter.supportsAction(ACTION_ID) &&
    !!namespace && !!name && !!uid && !certificate.metadata?.deletionTimestamp

  const access = useQuery({
    queryKey: ['resource-action-access', ACTION_ID, apiBase, connectionId ?? '', namespace, name, uid],
    queryFn: ({ signal }) => checkResourceActionAccess(ACTION_ID, { namespace, name }, { apiBase, connectionId, signal }),
    enabled,
    staleTime: ACCESS_STALE_MS,
    retry: false,
  })
  const radarRefusal = enabled ? radarRefusalCopy(access.data) : undefined
  const offered = enabled && (access.data?.access === 'allowed' || !!radarRefusal)
  const disabledReason = radarRefusal ?? (isCertificateIssuing(certificate)
    ? 'cert-manager is already issuing a certificate. Renewing does nothing until that attempt ends.'
    : undefined)

  const locator = JSON.stringify([connectionId ?? '', adapter.context ?? '', ACTION_ID, namespace, name])
  const identity = JSON.stringify([connectionId ?? '', adapter.context ?? '', ACTION_ID, namespace, name, uid])
  const session = useReviewedActionSession(adapter, identity, locator)
  const busy = session.isBusy()

  const review = () => session.start({
    identity,
    actionId: ACTION_ID,
    kind: 'certificates',
    subjectKind: 'Certificate',
    namespace,
    name,
    uid,
    title: `Renew Certificate ${name}`,
    fallbackEffect: 'Asks cert-manager to issue a new certificate now. It replaces the certificate in the Secret when the new one is issued.',
    confirmLabel: 'Request renewal',
    pendingLabel: 'Requesting…',
  })

  if (!offered && !session.draft) return null

  const button = (
    <button
      type="button"
      onClick={review}
      disabled={busy || !!disabledReason}
      aria-busy={busy}
      aria-label={disabledReason ? `Can't renew now: ${disabledReason}` : undefined}
      className={objectActionClass('write')}
    >
      <RefreshCw className="h-3.5 w-3.5" />
      Renew now
    </button>
  )
  return (
    <>
      {offered && (disabledReason ? <Tooltip content={disabledReason}><span className="inline-flex">{button}</span></Tooltip> : button)}
      <ReviewedActionDialog session={session} adapter={adapter} />
    </>
  )
}
