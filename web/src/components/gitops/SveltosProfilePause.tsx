import { useEffect, useId, useMemo, useState, useSyncExternalStore } from 'react'
import { CirclePause, CirclePlay } from 'lucide-react'
import {
  ActionConfirmDialog,
  GitOpsWriteWarning,
  SVELTOS_CONFIG_GROUP,
  SVELTOS_PAUSE_ANNOTATION,
  Tooltip,
  canConfirmGitOpsWrite,
  formatSveltosCompactTargets,
  gitOpsDetailTargetForOwner,
  gitOpsRouteForOwner,
  gitOpsWriteGuardKey,
  isSveltosDetailRouteTarget,
  type GitOpsWrite,
  type SveltosProfileDetail,
  type SveltosProfileOverview,
} from '@skyhook-io/k8s-ui'
import { pluralize } from '@skyhook-io/k8s-ui/utils/pluralize'
import { getApiBase, subscribeApiBase } from '../../api/config'
import { connectionHeaderValue } from '../../api/connectionBinding'
import { useGitOpsActionCapabilities } from '../../api/client'
import {
  useSveltosProfilePause,
  type SveltosProfilePauseResult,
} from '../../api/resourceActions'
import { useGitOpsWriteGuard } from '../../hooks/useGitOpsWriteGuard'
import { useNavCustomization } from '../../context/NavCustomization'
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
  | 'delivery'
  | 'hasClusterPausedTarget'
  | 'hasNonRetriableFailure'
  | 'labels'
  | 'annotations'
  | 'ownerReferences'
  | 'relationships'
> & Partial<Pick<SveltosProfileDetail, 'specSummary' | 'envelopeTruncated'>>

export interface ReviewedSveltosProfile {
  profile: SveltosProfilePauseData
  uid: string
  resourceVersion: string
  apiBase: string
  hasExplicitApiBase: boolean
  connectionId: string | undefined
  pause: boolean
}

export function sveltosOverviewToPauseData(profile: SveltosProfileOverview): SveltosProfilePauseData {
  return {
    kind: profile.kind,
    namespace: profile.namespace,
    name: profile.name,
    uid: profile.uid,
    resourceVersion: profile.resourceVersion,
    deletionTimestamp: profile.deletionTimestamp,
    syncMode: profile.syncMode,
    paused: profile.paused,
    pauseAnnotationPresent: profile.pauseAnnotationPresent,
    pauseState: profile.pauseState,
    reconciliationLabel: profile.reconciliationLabel,
    targetsNotEvaluated: profile.targetsNotEvaluated,
    delivery: profile.delivery,
    labels: profile.labels,
  }
}

export function sveltosPauseOutcomeMessage(pause: boolean, outcome: SveltosProfilePauseResult['outcome']): string {
  if (outcome === 'already_in_desired_state') {
    return pause ? 'Profile was already paused.' : 'Profile was already resumed.'
  }
  return pause ? 'Profile pause request accepted.' : 'Profile resume request accepted.'
}

export interface SveltosProfilePauseProps {
  profile: SveltosProfilePauseData
  /** Reason the Pause/Resume action is disabled (e.g. RBAC preflight denial). */
  disabledReason?: string
  /**
   * Explicit Radar API base for hosts (such as Radar Hub) targeting a specific
   * cluster without mutating the global API base. When provided, every read and
   * write the control makes targets this base and the host is responsible for
   * capability gating.
   */
  apiBase?: string
  /** Called after a pause/resume write succeeds so a host can invalidate its own queries. */
  onWritten?: (result: SveltosProfilePauseResult) => void
  /** Skip automatic active profile-detail refetch when the caller issues its own scoped fresh read. */
  skipProfileRefetch?: boolean
  /** Skip automatic active overview refetch when the caller settles overview rows from its own fresh read. */
  skipOverviewRefetch?: boolean
  /**
   * Opens a GitOps owner or manager named in the confirmation's revert warning.
   * Hosts whose routes differ from Radar's (Radar Hub's fleet pages carry the
   * management cluster in the path) pass their own; by default Radar's route is used.
   */
  onOpenOwner?: (owner: SveltosPauseOwnerRef) => void
}

type SveltosPauseOwnerRef = Parameters<typeof gitOpsRouteForOwner>[0]

export function SveltosProfilePause({ profile, disabledReason, apiBase, onWritten, skipProfileRefetch, skipOverviewRefetch, onOpenOwner }: SveltosProfilePauseProps) {
  const [reviewed, setReviewed] = useState<ReviewedSveltosProfile | null>(null)
  const reasonId = useId()
  const globalApiBase = useSyncExternalStore(subscribeApiBase, getApiBase, getApiBase)
  const normalizedExplicitApiBase = apiBase ? apiBase.replace(/\/+$/, '') : undefined
  const resolvedApiBase = normalizedExplicitApiBase ?? globalApiBase

  const targetChanged = Boolean(
    reviewed && (reviewed.apiBase !== resolvedApiBase || reviewed.uid !== profile.uid),
  )

  useEffect(() => {
    if (targetChanged) setReviewed(null)
  }, [targetChanged])

  const { uid, resourceVersion, deletionTimestamp, pauseAnnotationPresent } = profile
  const lifecycleDisabled = !uid || !resourceVersion || (Boolean(deletionTimestamp) && !pauseAnnotationPresent)
  const effectiveDisabledReason = lifecycleDisabled
    ? (Boolean(deletionTimestamp) && !pauseAnnotationPresent ? 'Resource is terminating; mutating actions are gated until finalizers complete.' : undefined)
    : disabledReason
  const buttonDisabled = lifecycleDisabled || Boolean(disabledReason)
  const hasDisabledReason = Boolean(buttonDisabled && effectiveDisabledReason)
  const buttonLabel = pauseAnnotationPresent ? 'Resume' : 'Pause'

  return (
    <>
      {hasDisabledReason && <span id={reasonId} className="sr-only">{effectiveDisabledReason}</span>}
      <Tooltip content={effectiveDisabledReason} disabled={!hasDisabledReason} preserveWords={hasDisabledReason}>
        <button
          type="button"
          className="btn-secondary inline-flex shrink-0 items-center gap-1.5 whitespace-nowrap px-2.5 py-1.5 text-xs font-medium disabled:cursor-not-allowed disabled:opacity-50 aria-disabled:cursor-not-allowed aria-disabled:opacity-50"
          disabled={lifecycleDisabled}
          aria-disabled={buttonDisabled || undefined}
          aria-describedby={hasDisabledReason ? reasonId : undefined}
          onClick={() => {
            if (buttonDisabled || !uid || !resourceVersion) return
            setReviewed({
              profile,
              uid,
              resourceVersion,
              apiBase: resolvedApiBase,
              hasExplicitApiBase: Boolean(normalizedExplicitApiBase),
              connectionId: connectionHeaderValue(resolvedApiBase),
              pause: !pauseAnnotationPresent,
            })
          }}
        >
          {pauseAnnotationPresent ? <CirclePlay className="h-3.5 w-3.5" aria-hidden /> : <CirclePause className="h-3.5 w-3.5" aria-hidden />}
          {buttonLabel}
        </button>
      </Tooltip>
      {reviewed && !targetChanged && (
        <SveltosProfilePauseDialog
          reviewed={reviewed}
          changed={resourceVersion !== reviewed.resourceVersion}
          onWritten={onWritten}
          skipProfileRefetch={skipProfileRefetch}
          skipOverviewRefetch={skipOverviewRefetch}
          onOpenOwner={onOpenOwner}
          onClose={() => setReviewed(null)}
        />
      )}
    </>
  )
}

export interface SveltosProfilePauseDialogProps {
  reviewed: ReviewedSveltosProfile
  changed: boolean
  onWritten?: (result: SveltosProfilePauseResult) => void
  skipProfileRefetch?: boolean
  skipOverviewRefetch?: boolean
  onOpenOwner?: (owner: SveltosPauseOwnerRef) => void
  onClose: () => void
}

export function SveltosProfilePauseDialog(props: SveltosProfilePauseDialogProps) {
  if (props.reviewed.hasExplicitApiBase) {
    return <SveltosProfilePauseDialogInner {...props} />
  }
  return <SveltosProfilePauseDialogWithCapabilities {...props} />
}

function SveltosProfilePauseDialogWithCapabilities(props: SveltosProfilePauseDialogProps) {
  const { profile, pause } = props.reviewed
  const kindPlural = profile.kind === 'ClusterProfile' ? 'clusterprofiles' : 'profiles'
  const actionKey = pause ? 'pause' : 'resume'
  const capabilities = useGitOpsActionCapabilities(
    kindPlural,
    SVELTOS_CONFIG_GROUP,
    profile.namespace,
    profile.name,
    true,
  )
  return (
    <SveltosProfilePauseDialogInner
      {...props}
      permissionDeniedReason={capabilities.disabledReasons[actionKey]}
      checkingPermissions={capabilities.isLoading}
    />
  )
}

function SveltosProfilePauseDialogInner({
  reviewed,
  changed,
  onWritten,
  skipProfileRefetch,
  skipOverviewRefetch,
  onOpenOwner,
  onClose,
  permissionDeniedReason,
  checkingPermissions = false,
}: SveltosProfilePauseDialogProps & {
  permissionDeniedReason?: string
  checkingPermissions?: boolean
}) {
  const { profile, resourceVersion, pause, apiBase: boundApiBase, hasExplicitApiBase, connectionId: boundConnectionId } = reviewed
  const { kind, name, namespace, deletionTimestamp, syncMode, targetsNotEvaluated, delivery, hasClusterPausedTarget, hasNonRetriableFailure } = profile
  const targetCount = delivery.counts.total
  const explicitApiBase = hasExplicitApiBase ? boundApiBase : undefined
  const kindPlural = kind === 'ClusterProfile' ? 'clusterprofiles' : 'profiles'
  const mutation = useSveltosProfilePause(pause, { apiBase: explicitApiBase, onWritten, skipProfileRefetch, skipOverviewRefetch })
  const navigate = useWorkspaceNavigate()
  const { resolveGitOpsDetailRoute, onHostNavigate } = useNavCustomization()
  const openDefaultOwner = (owner: SveltosPauseOwnerRef) => {
    const target = gitOpsDetailTargetForOwner(owner)
    if (target && isSveltosDetailRouteTarget(target) && resolveGitOpsDetailRoute) {
      const url = resolveGitOpsDetailRoute(target)
      if (onHostNavigate) onHostNavigate(url)
      else window.location.assign(url)
      return
    }
    navigate(gitOpsRouteForOwner(owner))
  }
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
  const guardOwner = guard?.owner
  const openGuardOwner = guardOwner
    ? () => (onOpenOwner ? onOpenOwner(guardOwner) : openDefaultOwner(guardOwner))
    : undefined

  const notes: string[] = []
  const recordedTargets = targetsNotEvaluated ? undefined : `Last recorded targets · ${pluralize(targetCount, 'cluster')}`
  let effect: string
  if (pause) {
    effect = 'Pausing stops profile reconciliation. Profile edits and changes to which clusters match wait until you resume.'
    notes.push('Existing ClusterSummaries keep reconciling the last profile spec they received. Changes to ConfigMaps or Secrets that spec already references can still deploy. Retries and enabled drift correction continue.')
    if (recordedTargets) notes.push(recordedTargets)
  } else {
    if (profile.specSummary) {
      notes.push(`Target rule · ${formatSveltosCompactTargets(profile) ?? 'No selector or references configured'}`)
    }
    if (recordedTargets) notes.push(recordedTargets)
    if (deletionTimestamp) {
      effect = 'Resuming lets Sveltos finish deleting this profile and clean up.'
    } else {
      effect = 'Sveltos resumes matching clusters and reconciling in the profile’s sync mode.'
      if (syncMode === 'DryRun') notes.push('DryRun only reports a plan, including any cleanup.')
      else if (syncMode === 'OneTime') notes.push('OneTime skips updates to existing matching targets and can clean up former targets.')
      else if (syncMode === 'Continuous' || syncMode === 'ContinuousWithDriftDetection') {
        const cleanup = !profile.specSummary
          ? 'Sveltos follows the profile’s cleanup policy for clusters that no longer match.'
          : profile.specSummary.stopMatchingBehavior === 'LeavePolicies'
            ? 'Clusters that no longer match keep what this profile deployed.'
            : 'Sveltos removes what this profile deployed from clusters that no longer match.'
        notes.push(`Matching clusters that lack this profile get it. ${cleanup}`)
      } else notes.push('Sveltos can clean up former targets.')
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
      onConfirm={() => {
        if (changed || permissionDeniedReason || checkingPermissions) return
        mutation.mutate(
          {
            kind: kindPlural,
            namespace,
            name,
            uid: reviewed.uid,
            resourceVersion,
            apiBase: boundApiBase,
            connectionId: boundConnectionId,
          },
          {
            onSuccess: () => {
              onClose()
            },
          },
        )
      }}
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
          onOpenOwner={openGuardOwner}
          onOpenManager={owner => (onOpenOwner ? onOpenOwner(owner) : openDefaultOwner(owner))}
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
      disabledReason={permissionDeniedReason}
      incompleteReason={changed ? 'The profile changed' : checkingPermissions ? 'Checking permissions…' : undefined}
    />
  )
}
