import { useEffect, useState } from 'react'
import { Disclosure } from '@skyhook-io/k8s-ui/components/ui/Disclosure'
import { RowActionMenu } from '@skyhook-io/k8s-ui/components/ui/RowActionMenu'
import { fetchResourceWithRelationships } from '../../api/client'
import { useQuery } from '@tanstack/react-query'
import { CirclePause, CirclePlay } from 'lucide-react'
import {
  RESOURCE_ACTION_IDS, ReviewedActionDialog, SveltosResume, Tooltip, objectActionClass, useReviewedActionSession,
  type ResourceWithRelationships, type ResourceActionID, type ResourceActionClientAdapter, type ReviewedActionSession,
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
  spec?: { syncMode?: string }
  metadata?: { name?: string; namespace?: string; uid?: string; resourceVersion?: string; annotations?: Record<string, string>; deletionTimestamp?: string }
}

export function SveltosPauseAction({ profile, adapter, enabled, menu = false, onCompleted }: {
  profile: SveltosProfile
  adapter: ResourceActionClientAdapter
  enabled: boolean
  onCompleted?: () => void
  menu?: boolean
}) {
  const { kind, metadata } = profile
  if (!enabled || !isApiGroup(profile.apiVersion, group) || (kind !== 'ClusterProfile' && kind !== 'Profile')) return null
  if (!metadata?.uid || !metadata.name) return null
  const resume = SVELTOS_PAUSE_ANNOTATION in (metadata.annotations ?? {})
  const actionId = kind === 'Profile'
    ? resume ? RESOURCE_ACTION_IDS.sveltosProfileResume : RESOURCE_ACTION_IDS.sveltosProfilePause
    : resume ? RESOURCE_ACTION_IDS.sveltosClusterProfileResume : RESOURCE_ACTION_IDS.sveltosClusterProfilePause
  if (adapter.support !== 'supported' || !adapter.supportsAction(actionId)) return null
  return <ProfileButton mode={profile.spec?.syncMode} onCompleted={onCompleted} menu={menu} kind={kind} metadata={metadata} adapter={adapter} actionId={actionId} resume={resume} />
}

function ProfileButton({ mode, kind, metadata, adapter, actionId, resume, menu, onCompleted }: {
  onCompleted?: () => void
  menu: boolean
  kind: 'ClusterProfile' | 'Profile'
  mode?: string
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
  const [menuOpen, setMenuOpen] = useState(false)
  const access = useQuery({
    queryKey: resourceActionAccessKey(actionId, namespace, name, uid, apiBase, connectionId),
    queryFn: ({ signal }) => checkResourceActionAccess(actionId, { namespace, name }, { apiBase, connectionId, signal }),
    enabled: !!identity && (!menu || menuOpen),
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
      identity, actionId, onCompleted, kind: resource, subjectKind: kind, namespace, name, uid,
      title: `${label} ${kind} ${name}`,
      fallbackEffect: `${label} this profile in Sveltos.`,
      confirmLabel: label,
      pendingLabel: resume ? 'Resuming…' : 'Pausing…',
      disruptive: resume && !!deletionTimestamp,
    })
  }
  const trigger = menu ? (
    <RowActionMenu portal onOpenChange={setMenuOpen} items={[{
      key: verb, label: label + '…', icon: Icon, onClick: start,
      disabled: !!blocked || !identity || session.isBusy(), disabledReason: blocked, description: blocked,
    }]} />
  ) : (
    <button type="button" className={objectActionClass('write')} disabled={!!blocked || !identity || session.isBusy()}
      aria-busy={session.isBusy()} aria-label={blocked ? `Can't ${verb}: ${blocked}` : undefined} onClick={start}>
      <Icon className="h-3.5 w-3.5" aria-hidden />
      {label}…
    </button>
  )
  return (
    <>
      {blocked && !menu ? <Tooltip content={blocked}><span>{trigger}</span></Tooltip> : trigger}
      {session.draft?.open && <ProfileReview mode={mode} session={session} adapter={adapter} />}
    </>
  )
}

function ProfileReview({ session, adapter, mode }: { mode?: string; session: ReviewedActionSession; adapter: ResourceActionClientAdapter }) {
  const draft = session.draft!
  const { preview, config, connectionId } = draft
  const { subjectKind: kind, namespace, name, actionId, uid } = config
  const guard = usePauseGuard({ kind, group, namespace, name }, [SVELTOS_PAUSE_ANNOTATION])
  const resume = actionId === RESOURCE_ACTION_IDS.sveltosProfileResume || actionId === RESOURCE_ACTION_IDS.sveltosClusterProfileResume
  const changes = preview?.changes.some(change => change.deltas?.length)
  const check = resume && changes
  const version = preview?.fromPreview.preconditions.find((entry): entry is { resourceVersion: string } =>
    !!entry && typeof entry === 'object' && 'uid' in entry && entry.uid === uid &&
    'resourceVersion' in entry && typeof entry.resourceVersion === 'string')
  const [review, setReview] = useState<{
    preview: typeof preview
    result?: ResourceWithRelationships<SveltosProfile>
  }>()
  // Reapproval can replace the preview in an open dialog. Only show a read
  // started after this particular preview, even when its digest is unchanged.
  useEffect(() => {
    if (!check) return
    let active = true
    fetchResourceWithRelationships<SveltosProfile>(config.kind, namespace, name, group).then(result => {
      if (active) setReview({ preview, result })
    }, () => {
      if (active) setReview({ preview })
    })
    return () => { active = false }
  }, [check, preview, config.kind, namespace, name, connectionId])

  const loading = !!check && review?.preview !== preview
  const data = review?.preview === preview ? review?.result : undefined
  const profile = data?.resource
  const matches = !!profile?.metadata && profile.metadata.uid === uid && !!version && version.resourceVersion === profile.metadata.resourceVersion
  const impact = matches && data?.sveltos?.results?.resume
  const specific = impact && (impact.leaving?.length || impact.joining?.length || impact.pending?.length ||
    impact.removals?.length || impact.changedFields?.length || impact.stillPaused || impact.comparisonIncomplete)
  const details = impact && <SveltosResume dialog summarized={!specific} preview={impact} spec={profile?.spec} />
  const legacyPause = mode === 'DryRun' ? 'Existing previews can still refresh during a pause.'
    : mode === 'OneTime' ? 'Unfinished deployments can still retry during a pause.'
    : 'Existing clusters can still apply source changes and retry failures during a pause.'
  return <ReviewedActionDialog session={session} adapter={adapter} {...guard} guardSatisfied={guard.guardSatisfied && !loading}
    effect={specific ? details : undefined}>
    {check && !specific && (loading ? <p role="status">Checking what will change…</p>
      : impact ? details
      : !(matches && profile?.metadata?.deletionTimestamp) && <p role="status">Radar couldn’t check what’s waiting. Changes may still take effect.</p>)}
    {!resume && changes && <Disclosure summary="On Sveltos before 1.19" className="text-xs text-theme-text-secondary">
      {legacyPause}
    </Disclosure>}
  </ReviewedActionDialog>
}
