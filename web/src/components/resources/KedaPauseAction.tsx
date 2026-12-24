import { useEffect, useId, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { CirclePause, CirclePlay, Scale } from 'lucide-react'
import {
  GitOpsWriteWarning,
  RESOURCE_ACTION_IDS,
  ReplicaStepper,
  ReviewedActionDialog,
  Tooltip,
  canConfirmGitOpsWrite,
  gitOpsWriteGuardKey,
  getKedaPause,
  gitOpsRouteForOwner,
  objectActionClass,
  objectReferenceToResourceRef,
  radarUpgradeNoteText,
  useReviewedActionSession,
  KEDA_PAUSED_ANNOTATION,
  KEDA_PAUSED_REPLICAS_ANNOTATION,
  type GitOpsWrite,
  type ResourceActionClientAdapter,
  type ReviewedActionSession,
} from '@skyhook-io/k8s-ui'
import { getApiBase } from '../../api/config'
import { connectionHeaderValue, useCurrentConnectionId } from '../../api/connectionBinding'
import { useRadarFeature, useResource } from '../../api/client'
import { checkResourceActionAccess } from '../../api/resourceActions'
import { useSharedServiceAccount } from '../../contexts/CapabilitiesContext'
import { useGitOpsWriteGuard } from '../../hooks/useGitOpsWriteGuard'
import { kindToPluralWithGroup } from '../../utils/navigation'
import { useWorkspaceNavigate } from '../workspace/useWorkspaceNavigate'
import { ACCESS_STALE_MS, radarRefusalCopy } from './KueueWorkloadActiveAction'

const KEDA_GROUP = 'keda.sh'
const MAX_REPLICAS = 10000
const BUTTON = objectActionClass('write')

export interface KedaScaler {
  apiVersion?: string
  kind?: string
  metadata?: { uid?: string; name?: string; namespace?: string; deletionTimestamp?: string; annotations?: Record<string, string> }
  spec?: { minReplicaCount?: number; scaleTargetRef?: { apiVersion?: string; kind?: string; name?: string } }
}

type Verb = 'pause' | 'resume'
type Slot = Verb | 'replicas'

export function kedaPauseAccessKey(
  verb: Verb,
  kind: string,
  namespace: string,
  name: string,
  uid: string,
  base = getApiBase(),
  connection = connectionHeaderValue(base),
) {
  return ['resource-action-access', `${KEDA_GROUP}/${kind}/${verb}`, base, connection ?? '', namespace, name, uid] as const
}

/** An older KEDA keeps pausing on a leftover paused: "false", which Resume removes. */
function offersResume(scaler: KedaScaler): boolean {
  const pause = getKedaPause(scaler)
  return pause.full || (pause.resumeRequested && KEDA_PAUSED_ANNOTATION in (scaler.metadata?.annotations ?? {}))
}

/** Pause, Resume and Set replicas for a KEDA ScaledObject; Pause and Resume for a ScaledJob. */
export function KedaPauseAction({ scaler, adapter, enabled = true }: {
  scaler: KedaScaler
  adapter: ResourceActionClientAdapter
  enabled?: boolean
}) {
  const kind = scaler.kind === 'ScaledJob' ? 'ScaledJob' : 'ScaledObject'
  const namespace = scaler.metadata?.namespace ?? ''
  const name = scaler.metadata?.name ?? ''
  const uid = scaler.metadata?.uid ?? ''
  const verb: Verb = offersResume(scaler) ? 'resume' : 'pause'
  const actionId = {
    ScaledObject: { pause: RESOURCE_ACTION_IDS.scaledObjectPause, resume: RESOURCE_ACTION_IDS.scaledObjectResume },
    ScaledJob: { pause: RESOURCE_ACTION_IDS.scaledJobPause, resume: RESOURCE_ACTION_IDS.scaledJobResume },
  }[kind]

  const feature = useRadarFeature('kedaPause')
  const sharedServiceAccount = useSharedServiceAccount()
  const apiBase = getApiBase()
  const headerConnectionId = useCurrentConnectionId(apiBase)
  const connectionId = adapter.getConnectionId ? adapter.getConnectionId() : headerConnectionId
  const supported = feature.support === 'supported' && adapter.support === 'supported' && adapter.supportsAction(actionId[verb])
  // Both verbs need get and patch on the object, so one answer covers every button.
  const access = useQuery({
    queryKey: kedaPauseAccessKey(verb, kind, namespace, name, uid, apiBase, connectionId),
    queryFn: ({ signal }) => checkResourceActionAccess(actionId[verb], { namespace, name }, { apiBase, connectionId, signal }),
    enabled: enabled && supported && !!uid,
    staleTime: ACCESS_STALE_MS,
    retry: false,
  })

  const locator = enabled && namespace && name ? JSON.stringify([connectionId ?? '', adapter.context ?? '', kind, namespace, name]) : null
  const identity = locator && uid ? `${locator}/${uid}` : null
  const session = useReviewedActionSession(adapter, identity, locator)

  const resource = kind === 'ScaledJob' ? 'scaledjobs' : 'scaledobjects'
  const blocked = (() => {
    if (feature.blockedReason) return feature.blockedReason
    if (feature.upgrade) return radarUpgradeNoteText(feature.upgrade)
    if (!supported) return 'Reviewed actions aren’t available on this Radar.'
    if (scaler.metadata?.deletionTimestamp) return `This ${kind} is being deleted.`
    if (access.data?.access === 'denied') {
      return radarRefusalCopy(access.data) ?? (sharedServiceAccount
        ? `Radar’s ServiceAccount can’t change ${kind}s. Ask a cluster admin to grant it get and patch on ${resource}.${KEDA_GROUP} (Helm value rbac.additionalRules).`
        : `You don’t have permission to ${verb} this ${kind}. It needs get and patch on ${resource}.${KEDA_GROUP}.`)
    }
    if (access.data?.access === 'allowed') return undefined
    return access.data || access.isError ? `Couldn’t check your permission to ${verb} this ${kind}.` : 'Checking your permission…'
  })()

  const start = (slot: Slot) => {
    if (!identity || blocked) return
    const target = kind === 'ScaledJob' ? name : `autoscaling for ${name}`
    const common = { slot, identity, kind: resource, subjectKind: kind, namespace, name, uid }
    if (slot === 'resume') {
      session.start({
        ...common,
        actionId: actionId.resume,
        title: `Resume ${target}`,
        fallbackEffect: kind === 'ScaledJob' ? 'KEDA can start Jobs again right away.' : 'KEDA recreates its HPA and can scale the workload right away, up or down.',
        confirmLabel: 'Resume',
        pendingLabel: 'Resuming…',
      })
      return
    }
    session.start({
      ...common,
      actionId: actionId.pause,
      parameters: {},
      title: slot === 'replicas' ? `Set replicas for ${scaler.spec?.scaleTargetRef?.name ?? name}` : `Pause ${target}`,
      fallbackEffect: slot === 'replicas'
        ? 'Autoscaling stays paused and KEDA holds the workload at this count.'
        : kind === 'ScaledJob' ? 'KEDA starts no new Jobs. Jobs already running continue.' : 'KEDA stops scaling this workload.',
      confirmLabel: slot === 'replicas' ? 'Set replicas' : 'Pause',
      pendingLabel: slot === 'replicas' ? 'Saving…' : 'Pausing…',
      deferPreview: slot === 'replicas',
      successMessage: slot === 'replicas' ? () => 'Replica count requested' : undefined,
    })
  }

  const buttons: Array<{ slot: Slot; label: string; icon: typeof CirclePause }> = verb === 'pause'
    ? [{ slot: 'pause', label: 'Pause…', icon: CirclePause }]
    : [
        { slot: 'resume', label: 'Resume…', icon: CirclePlay },
        ...(kind === 'ScaledObject' && getKedaPause(scaler).full ? [{ slot: 'replicas' as const, label: 'Set replicas…', icon: Scale }] : []),
      ]

  return (
    <>
      {buttons.map(({ slot, label, icon: Icon }) => {
        const button = (
          <button
            key={slot}
            type="button"
            className={BUTTON}
            disabled={!!blocked || !identity || session.isBusy(slot)}
            aria-busy={session.isBusy(slot)}
            aria-label={blocked ? `Can't ${label.replace('…', '').toLowerCase()}: ${blocked}` : undefined}
            onClick={() => start(slot)}
          >
            <Icon className="h-3.5 w-3.5" aria-hidden />
            {label}
          </button>
        )
        return blocked ? <Tooltip key={slot} content={blocked}><span>{button}</span></Tooltip> : button
      })}
      {session.draft?.open && <KedaPauseDialog key={session.draft.config.slot} scaler={scaler} kind={kind} session={session} adapter={adapter} />}
    </>
  )
}

// Mounted only while open, so the workload and the GitOps evidence are read
// only for an action the user started.
function KedaPauseDialog({ scaler, kind, session, adapter }: {
  scaler: KedaScaler
  kind: 'ScaledObject' | 'ScaledJob'
  session: ReviewedActionSession
  adapter: ResourceActionClientAdapter
}) {
  const draft = session.draft!
  const { namespace, name } = draft.config
  const slot = draft.config.slot as Slot
  const choosesReplicas = kind === 'ScaledObject' && slot !== 'resume'
  const choiceId = useId()
  const navigate = useWorkspaceNavigate()

  const scaleTarget = scaler.spec?.scaleTargetRef
  const targetRef = choosesReplicas
    ? objectReferenceToResourceRef({ apiVersion: scaleTarget?.apiVersion || 'apps/v1', kind: scaleTarget?.kind || 'Deployment', namespace, name: scaleTarget?.name })
    : null
  const workload = useResource<{ spec?: { replicas?: unknown } }>(
    targetRef ? kindToPluralWithGroup(targetRef.kind, targetRef.group ?? '') : '',
    targetRef?.namespace ?? '',
    targetRef?.name ?? '',
    targetRef?.group || undefined,
    { enabled: !!targetRef },
  )
  const held = getKedaPause(scaler).replicas

  const [chosen, setChosen] = useState<number | null>(null)
  const [holding, setHolding] = useState(slot === 'replicas')
  // Without a held count, start from the count running now, not a cached one.
  // It is stored, so the number shown stays the one previewed when the workload
  // changes later.
  const needsCount = slot === 'replicas' && held === undefined && chosen === null
  const waitingForCount = needsCount && workload.isFetching && workload.failureCount === 0
  const stale = waitingForCount || (slot === 'replicas' && workload.failureCount > 0)
  const current = !stale && typeof workload.data?.spec?.replicas === 'number' ? workload.data.spec.replicas : undefined
  const replicas = chosen ?? held ?? current ?? Math.max(scaler.spec?.minReplicaCount ?? 0, 1)
  const preselected = needsCount ? current : undefined
  const { repreview } = session
  useEffect(() => {
    if (preselected === undefined) return
    setChosen(preselected)
    repreview({ replicas: preselected })
  }, [preselected, repreview])
  const unchanged = slot === 'replicas' && (chosen === null || chosen === held)
  const countPrompt = held === undefined ? 'Choose a replica count' : 'Choose a different replica count'

  const choose = (next: number) => {
    const count = Math.min(MAX_REPLICAS, Math.max(0, next))
    setChosen(count)
    if (slot === 'replicas' && count === held) session.clearPreview({ replicas: count })
    else repreview({ replicas: count })
  }
  const hold = (next: boolean) => {
    setHolding(next)
    if (next) choose(replicas)
    else repreview({})
  }

  const [acknowledgedKey, setAcknowledgedKey] = useState('')
  const annotations = kind === 'ScaledJob' ? [KEDA_PAUSED_ANNOTATION] : [KEDA_PAUSED_ANNOTATION, KEDA_PAUSED_REPLICAS_ANNOTATION]
  const sets = slot === 'resume' ? undefined : holding ? KEDA_PAUSED_REPLICAS_ANNOTATION : KEDA_PAUSED_ANNOTATION
  const changes = annotations.filter((key) => key === sets || key in (scaler.metadata?.annotations ?? {}))
  const paths = (keys: string[]) => keys.map((key) => `metadata.annotations["${key}"]`)
  const writes: GitOpsWrite[] = [{ scope: 'metadata', paths: paths(changes) }]
  const { guard } = useGitOpsWriteGuard({ target: { kind, group: KEDA_GROUP, namespace, name }, writes, evidencePaths: paths(annotations) })
  const guardKey = gitOpsWriteGuardKey(guard)
  const acknowledged = guardKey !== '' && acknowledgedKey === guardKey
  const ownerRoute = guard?.owner ? gitOpsRouteForOwner(guard.owner) : null

  const stepper = waitingForCount ? (
    <p className="text-theme-text-secondary">Reading the current replica count…</p>
  ) : (
    <div className="space-y-2">
      <ReplicaStepper value={replicas} current={slot === 'replicas' ? current : undefined} disabled={session.isExecuting} onChange={choose} />
    </div>
  )
  return (
    <ReviewedActionDialog
      session={session}
      adapter={adapter}
      disruptive={holding && replicas === 0}
      incompleteReason={waitingForCount ? 'Preview pending' : unchanged ? countPrompt : undefined}
      warnings={slot === 'pause' && choosesReplicas && !holding && current === 0
        ? [`${targetRef!.kind} ${targetRef!.name} has 0 replicas now. If it still has 0 when KEDA pauses it, triggers can’t start Pods until autoscaling is resumed.`]
        : undefined}
      guard={guard ? (
        <GitOpsWriteWarning
          guard={guard}
          acknowledged={acknowledged}
          onAcknowledgedChange={(value) => setAcknowledgedKey(value ? guardKey : '')}
          onOpenOwner={ownerRoute ? () => navigate(ownerRoute) : undefined}
          onOpenManager={(owner) => navigate(gitOpsRouteForOwner(owner))}
        />
      ) : null}
      guardSatisfied={guard ? canConfirmGitOpsWrite(guard, acknowledged) : false}
    >
      {slot === 'replicas' ? stepper : choosesReplicas ? (
        <fieldset disabled={session.isExecuting} className="space-y-2 text-sm text-theme-text-primary">
          <legend className="sr-only">Replicas while paused</legend>
          <label className="flex items-start gap-2">
            <input type="radio" name={choiceId} className="mt-1" checked={!holding} onChange={() => hold(false)} />
            {current === undefined ? 'Keep current replicas' : `Keep current replicas (${current} now)`}
          </label>
          <label className="flex items-start gap-2">
            <input type="radio" name={choiceId} className="mt-1" checked={holding} disabled={workload.isLoading && workload.failureCount === 0} onChange={() => hold(true)} />
            Hold at a set count
          </label>
          {holding && stepper}
        </fieldset>
      ) : undefined}
    </ReviewedActionDialog>
  )
}
