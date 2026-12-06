import { useEffect, useMemo, useState, useSyncExternalStore } from 'react'
import { CirclePause, CirclePlay } from 'lucide-react'
import {
  ActionConfirmDialog,
  GitOpsWriteWarning,
  SVELTOS_CONFIG_GROUP,
  SVELTOS_PAUSE_ANNOTATION,
  canConfirmGitOpsWrite,
  gitOpsRouteForOwner,
  gitOpsWriteGuardKey,
  type GitOpsWrite,
  type SveltosProfileDetail,
} from '@skyhook-io/k8s-ui'
import { pluralize } from '@skyhook-io/k8s-ui/utils/pluralize'
import { getApiBase, subscribeApiBase } from '../../api/config'
import { useCurrentConnectionId } from '../../api/connectionBinding'
import {
  useSveltosProfilePause,
  type SveltosProfilePauseResult,
} from '../../api/resourceActions'
import {
  clearPendingSveltosPauseWriteIfFresh,
  isSveltosResourceVersionAtLeast,
  sveltosPauseOverlayProfileKey,
  usePendingSveltosPauseWrite,
} from '../../api/sveltos'
import { useGitOpsWriteGuard } from '../../hooks/useGitOpsWriteGuard'
import { useWorkspaceNavigate } from '../workspace/useWorkspaceNavigate'

export type { SveltosProfilePauseResult }

const PAUSE_PATH = `metadata.annotations["${SVELTOS_PAUSE_ANNOTATION}"]`
const GUARDED_WRITES: GitOpsWrite[] = [{ scope: 'metadata', paths: [PAUSE_PATH] }]

export type SveltosProfilePauseData = Pick<
  SveltosProfileDetail,
  | 'kind'
  | 'namespace'
  | 'name'
  | 'uid'
  | 'resourceVersion'
  | 'deletionTimestamp'
  | 'syncMode'
  | 'paused'
  | 'pauseAnnotationPresent'
  | 'pauseState'
  | 'reconciliationLabel'
  | 'targetsNotEvaluated'
  | 'targetCount'
  | 'hasClusterPausedTarget'
  | 'hasNonRetriableFailure'
  | 'labels'
  | 'annotations'
  | 'ownerReferences'
  | 'relationships'
>

interface ReviewedProfile {
  profile: SveltosProfilePauseData
  uid: string
  resourceVersion: string
  apiBase: string
  hasExplicitApiBase: boolean
  pause: boolean
}

export interface SveltosProfilePauseProps {
  profile: SveltosProfilePauseData
  /**
   * Explicit Radar API base for hosts (such as Radar Hub) targeting a specific
   * cluster without mutating the global API base. When provided, every read and
   * write the control makes targets this base and the host is responsible for
   * capability gating.
   */
  apiBase?: string
  /** Called after a pause/resume write succeeds so a host can invalidate its own queries. */
  onWritten?: (result: SveltosProfilePauseResult) => void
}

export function SveltosProfilePause({ profile, apiBase, onWritten }: SveltosProfilePauseProps) {
  const [reviewed, setReviewed] = useState<ReviewedProfile | null>(null)
  const globalApiBase = useSyncExternalStore(subscribeApiBase, getApiBase, getApiBase)
  const normalizedExplicitApiBase = apiBase ? apiBase.replace(/\/+$/, '') : undefined
  const resolvedApiBase = normalizedExplicitApiBase ?? globalApiBase
  const connectionId = useCurrentConnectionId(resolvedApiBase)
  const profileKey = sveltosPauseOverlayProfileKey(profile)
  const pending = usePendingSveltosPauseWrite(resolvedApiBase, connectionId, profileKey)

  useEffect(() => {
    clearPendingSveltosPauseWriteIfFresh(resolvedApiBase, connectionId, profileKey, profile.resourceVersion)
  }, [resolvedApiBase, connectionId, profileKey, profile.resourceVersion])

  const targetChanged = Boolean(
    reviewed && (reviewed.apiBase !== resolvedApiBase || reviewed.uid !== profile.uid),
  )

  useEffect(() => {
    if (targetChanged) setReviewed(null)
  }, [targetChanged])

  const awaitingFreshDetail = Boolean(
    pending && !isSveltosResourceVersionAtLeast(profile.resourceVersion, pending.writtenVersion, pending.staleVersions),
  )

  const { resourceVersion, deletionTimestamp, pauseAnnotationPresent } = profile
  const buttonDisabled = awaitingFreshDetail || !resourceVersion || (Boolean(deletionTimestamp) && !pauseAnnotationPresent)
  const buttonLabel = awaitingFreshDetail
    ? (pending!.paused ? 'Pause requested' : 'Resume requested')
    : (pauseAnnotationPresent ? 'Resume' : 'Pause')
  const showPlayIcon = awaitingFreshDetail ? !pending!.paused : pauseAnnotationPresent

  return (
    <>
      <button
        type="button"
        className="btn-secondary inline-flex shrink-0 items-center gap-1.5 whitespace-nowrap px-2.5 py-1.5 text-xs font-medium disabled:cursor-not-allowed disabled:opacity-50"
        disabled={buttonDisabled}
        onClick={() => {
          if (buttonDisabled || !resourceVersion) return
          setReviewed({
            profile,
            uid: profile.uid,
            resourceVersion,
            apiBase: resolvedApiBase,
            hasExplicitApiBase: Boolean(normalizedExplicitApiBase),
            pause: !pauseAnnotationPresent,
          })
        }}
      >
        {showPlayIcon ? <CirclePlay className="h-3.5 w-3.5" aria-hidden /> : <CirclePause className="h-3.5 w-3.5" aria-hidden />}
        {buttonLabel}
      </button>
      {reviewed && !targetChanged && (
        <ProfilePauseDialog
          reviewed={reviewed}
          changed={resourceVersion !== reviewed.resourceVersion}
          onWritten={onWritten}
          onClose={() => setReviewed(null)}
        />
      )}
    </>
  )
}

function ProfilePauseDialog({ reviewed, changed, onWritten, onClose }: {
  reviewed: ReviewedProfile
  changed: boolean
  onWritten?: (result: SveltosProfilePauseResult) => void
  onClose: () => void
}) {
  const { profile, resourceVersion, pause, apiBase: boundApiBase, hasExplicitApiBase } = reviewed
  const { kind, name, namespace, deletionTimestamp, syncMode, targetsNotEvaluated, targetCount, hasClusterPausedTarget, hasNonRetriableFailure } = profile
  const explicitApiBase = hasExplicitApiBase ? boundApiBase : undefined
  const mutation = useSveltosProfilePause(pause, explicitApiBase ? { apiBase: explicitApiBase } : undefined)
  const navigate = useWorkspaceNavigate()
  const [ackedKey, setAckedKey] = useState('')

  const guardResource = useMemo(() => ({
    apiVersion: `${SVELTOS_CONFIG_GROUP}/v1beta1`,
    kind,
    metadata: {
      name,
      namespace: namespace || undefined,
      uid: profile.uid,
      resourceVersion: profile.resourceVersion,
      labels: profile.labels,
      annotations: profile.annotations,
      ownerReferences: profile.ownerReferences,
      deletionTimestamp,
    },
  }), [kind, name, namespace, profile.uid, profile.resourceVersion, profile.labels, profile.annotations, profile.ownerReferences, deletionTimestamp])

  const { guard } = useGitOpsWriteGuard({
    target: { kind, group: SVELTOS_CONFIG_GROUP, namespace, name },
    writes: GUARDED_WRITES,
    resource: guardResource,
    relationships: profile.relationships,
    relationshipsUnavailable: profile.relationships === undefined,
    checkLiveManager: true,
    apiBase: explicitApiBase,
  })
  const guardKey = gitOpsWriteGuardKey(guard)
  const acked = Boolean(guardKey) && ackedKey === guardKey
  const ownerRoute = guard?.owner ? gitOpsRouteForOwner(guard.owner) : null

  const notes: string[] = []
  let effect: string
  if (pause) {
    effect = 'Pausing stops profile reconciliation. Profile edits and changes to which clusters match wait until you resume.'
    notes.push('Existing ClusterSummaries keep reconciling the last profile spec they received. Changes to ConfigMaps or Secrets that spec already references can still deploy. Retries and enabled drift correction continue.')
    if (!targetsNotEvaluated) notes.push(`Last recorded targets · ${pluralize(targetCount, 'cluster')}`)
  } else {
    if (deletionTimestamp) {
      effect = 'Resuming lets Sveltos finish deleting this profile and clean up.'
    } else {
      effect = 'Sveltos resumes matching clusters and reconciling in the profile’s sync mode.'
      if (syncMode === 'DryRun') notes.push('DryRun only reports a plan, including any cleanup.')
      else if (syncMode === 'OneTime') notes.push('OneTime skips updates to existing matching targets and can clean up former targets.')
      else notes.push('Sveltos can clean up former targets.')
    }
    if (hasClusterPausedTarget) {
      notes.push('Clusters whose summaries report a pause stay paused.')
    }
    if (hasNonRetriableFailure) {
      notes.push('Features with a non-retryable failure stay failed until their configuration changes.')
    }
  }
  const warnings: string[] = []
  if (changed) warnings.push('This profile changed while this was open. Close this dialog and review the profile again.')

  return (
    <ActionConfirmDialog
      open
      onClose={onClose}
      onConfirm={() => mutation.mutate(
        {
          kind: kind === 'ClusterProfile' ? 'clusterprofiles' : 'profiles',
          namespace,
          name,
          uid: profile.uid,
          resourceVersion,
          apiBase: explicitApiBase,
        },
        {
          onSuccess: (result) => {
            onWritten?.(result)
            onClose()
          },
        },
      )}
      title={pause ? `Pause ${name}?` : `Resume ${name}?`}
      subject={{ kind, namespace, name }}
      effect={effect}
      notes={notes}
      warnings={warnings}
      guard={guard ? (
        <GitOpsWriteWarning
          guard={guard}
          acknowledged={acked}
          onAcknowledgedChange={value => setAckedKey(value ? guardKey : '')}
          onOpenOwner={ownerRoute ? () => navigate(ownerRoute) : undefined}
          onOpenManager={owner => navigate(gitOpsRouteForOwner(owner))}
        />
      ) : null}
      guardSatisfied={canConfirmGitOpsWrite(guard, acked)}
      writes={[{
        summary: `patch ${kind} ${namespace ? `${namespace}/` : ''}${name}`,
        detail: pause ? `${PAUSE_PATH} = "true"` : `remove ${PAUSE_PATH}`,
      }]}
      confirmLabel={pause ? 'Pause profile' : 'Resume profile'}
      isLoading={mutation.isPending}
      result={mutation.error ? { state: 'error', message: mutation.error.message } : undefined}
      incompleteReason={changed ? 'The profile changed' : undefined}
    />
  )
}
