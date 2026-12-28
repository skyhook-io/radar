import { useQuery } from '@tanstack/react-query'
import { CirclePause, CirclePlay } from 'lucide-react'
import {
  RESOURCE_ACTION_IDS, ReviewedActionDialog, Tooltip, objectActionClass, useReviewedActionSession,
  type ResourceActionID, type ResourceActionClientAdapter, type ReviewedActionSession,
} from '@skyhook-io/k8s-ui'
import { SVELTOS_CONFIG_GROUP as group, SVELTOS_PAUSE_ANNOTATION } from '@skyhook-io/k8s-ui/components/resources/resource-utils-sveltos'
import { isApiGroup } from '@skyhook-io/k8s-ui/components/resources/resource-primitives'
import { getApiBase } from '../../api/config'
import { useCurrentConnectionId } from '../../api/connectionBinding'
import { checkResourceActionAccess, resourceActionAccessKey } from '../../api/resourceActions'
import { useSharedServiceAccount } from '../../contexts/CapabilitiesContext'
import { ACCESS_STALE_MS } from './KueueWorkloadActiveAction'
import { pauseAccessReason, useOwnerGrantHint, usePauseGuard } from './pauseAction'

export interface SveltosProfile {
  kind?: string
  apiVersion?: string
  metadata?: { name?: string; namespace?: string; uid?: string; annotations?: Record<string, string>; deletionTimestamp?: string }
}

export function SveltosPauseAction({ profile, adapter, enabled }: {
  profile: SveltosProfile
  adapter: ResourceActionClientAdapter
  enabled: boolean
}) {
  const { kind, metadata } = profile
  if (!enabled || !isApiGroup(profile.apiVersion, group) || (kind !== 'ClusterProfile' && kind !== 'Profile')) return null
  if (!metadata?.uid || !metadata.name) return null
  const resume = SVELTOS_PAUSE_ANNOTATION in (metadata.annotations ?? {})
  const actionId = kind === 'Profile'
    ? resume ? RESOURCE_ACTION_IDS.sveltosProfileResume : RESOURCE_ACTION_IDS.sveltosProfilePause
    : resume ? RESOURCE_ACTION_IDS.sveltosClusterProfileResume : RESOURCE_ACTION_IDS.sveltosClusterProfilePause
  if (adapter.support !== 'supported' || !adapter.supportsAction(actionId)) return null
  return <ProfileButton kind={kind} metadata={metadata} adapter={adapter} actionId={actionId} resume={resume} />
}

function ProfileButton({ kind, metadata, adapter, actionId, resume }: {
  kind: 'ClusterProfile' | 'Profile'
  metadata: SveltosProfile['metadata']
  adapter: ResourceActionClientAdapter
  actionId: ResourceActionID
  resume: boolean
}) {
  const { namespace = '', name = '', uid = '', deletionTimestamp } = metadata ?? {}
  const resource = kind === 'Profile' ? 'profiles' : 'clusterprofiles'
  const hint = useOwnerGrantHint('sveltos', 'Sveltos', `get and patch on ${resource}.${group}`, kind === 'ClusterProfile' ? 'Profiles' : undefined)
  const shared = useSharedServiceAccount()
  const apiBase = getApiBase()
  const current = useCurrentConnectionId(apiBase)
  const connectionId = adapter.getConnectionId ? adapter.getConnectionId() : current
  const validScope = kind === 'ClusterProfile' ? !namespace : !!namespace
  const locator = name && validScope ? JSON.stringify([connectionId, adapter.context, kind, namespace, name]) : null
  const identity = locator && uid ? locator + uid : null
  const session = useReviewedActionSession(adapter, identity, locator)
  const access = useQuery({
    queryKey: resourceActionAccessKey(actionId, namespace, name, uid, apiBase, connectionId),
    queryFn: ({ signal }) => checkResourceActionAccess(actionId, { namespace, name }, { apiBase, connectionId, signal }),
    enabled: !!identity,
    staleTime: ACCESS_STALE_MS,
    retry: false,
  })
  const verb = resume ? 'resume' : 'pause'
  const label = resume ? 'Resume' : 'Pause'
  const Icon = resume ? CirclePlay : CirclePause
  const blocked = deletionTimestamp && !resume ? `This ${kind} is being deleted.`
    : pauseAccessReason(access.isSuccess ? access.data : undefined, access.isError, shared, verb, kind, resource, group, hint)
  const start = () => {
    if (!identity || blocked) return
    session.start({
      identity, actionId, kind: resource, subjectKind: kind, namespace, name, uid,
      title: `${label} ${kind} ${name}`,
      fallbackEffect: `${label} this profile in Sveltos.`,
      confirmLabel: label,
      pendingLabel: resume ? 'Resuming…' : 'Pausing…',
      disruptive: resume && !!deletionTimestamp,
    })
  }
  const button = (
    <button type="button" className={objectActionClass('write')} disabled={!!blocked || !identity || session.isBusy()}
      aria-busy={session.isBusy()} aria-label={blocked ? `Can't ${verb}: ${blocked}` : undefined} onClick={start}>
      <Icon className="h-3.5 w-3.5" aria-hidden />
      {label}…
    </button>
  )
  return (
    <>
      {blocked ? <Tooltip content={blocked}><span>{button}</span></Tooltip> : button}
      {session.draft?.open && <ProfileReview session={session} adapter={adapter} />}
    </>
  )
}

function ProfileReview({ session, adapter }: { session: ReviewedActionSession; adapter: ResourceActionClientAdapter }) {
  const { subjectKind: kind, namespace, name } = session.draft!.config
  const guard = usePauseGuard({ kind, group, namespace, name }, [SVELTOS_PAUSE_ANNOTATION])
  return <ReviewedActionDialog session={session} adapter={adapter} {...guard} />
}
