import { useGitOpsDetailNav } from './gitops-navigation'
import { useEffect, useId, useMemo, useState, useSyncExternalStore } from 'react'
import { CirclePause, CirclePlay, Lock } from 'lucide-react'
import {
  ActionConfirmDialog,
  GitOpsWriteWarning,
  SVELTOS_CONFIG_GROUP,
  SVELTOS_PAUSE_ANNOTATION,
  Tooltip,
  canConfirmGitOpsWrite,
  formatSveltosCompactTargets,
  formatSveltosPendingFeature,
  formatSveltosPendingItem,
  gitOpsRouteForOwner,
  gitOpsWriteGuardKey,
  type GitOpsWrite,
} from '@skyhook-io/k8s-ui'
import type { SveltosPauseOutcome, SveltosProfileDetail, SveltosProfileSummary } from '@skyhook-io/k8s-ui/types/sveltos'
import { pluralize } from '@skyhook-io/k8s-ui/utils/pluralize'
import { stripTrailingSlashes } from '@skyhook-io/k8s-ui/utils/url-path'
import { getApiBase, subscribeApiBase } from '../../api/config'
import { connectionHeaderValue } from '../../api/connectionBinding'
import { useGitOpsActionCapabilities } from '../../api/client'
import { useSveltosProfilePause } from '../../api/sveltos'
import { useGitOpsWriteGuard } from '../../hooks/useGitOpsWriteGuard'

const PAUSE_PATH = `metadata.annotations["${SVELTOS_PAUSE_ANNOTATION}"]`
const GUARDED_WRITES: GitOpsWrite[] = [{ scope: 'metadata', paths: [PAUSE_PATH] }]

export type SveltosProfilePauseData = Pick<
  SveltosProfileDetail,
  | 'kind'
  | 'namespace'
  | 'name'
  | 'uid'
  | 'resourceVersion'
  | 'generation'
  | 'deletionTimestamp'
  | 'syncMode'
  | 'paused'
  | 'pauseAnnotationPresent'
  | 'pauseState'
  | 'reconciliationLabel'
  | 'targetsNotEvaluated'
  | 'hasClusterPausedTarget'
  | 'hasNonRetriableFailure'
  | 'labels'
  | 'annotations'
  | 'relationships'
> & Pick<SveltosProfileSummary, 'delivery'> & Partial<Pick<SveltosProfileDetail, 'specSummary' | 'envelopeTruncated' | 'targets'>>

export interface ReviewedSveltosProfile {
  profile: SveltosProfilePauseData
  uid: string
  apiBase: string
  hasExplicitApiBase: boolean
  connectionId: string | undefined
  pause: boolean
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
  onWritten?: (result: SveltosPauseOutcome) => void
  /** Called when the write is refused because the profile changed, so a host can reload its own copy. */
  onConflict?: () => void
  /**
   * Opens a GitOps owner or manager named in the confirmation's revert warning.
   * Hosts whose routes differ from Radar's (Radar Hub's fleet pages carry the
   * management cluster in the path) pass their own; by default Radar's route is used.
   */
  onOpenOwner?: (owner: SveltosPauseOwnerRef) => void
}

type SveltosPauseOwnerRef = Parameters<typeof gitOpsRouteForOwner>[0]

export function SveltosProfilePause({ profile, disabledReason, apiBase, onWritten, onConflict, onOpenOwner }: SveltosProfilePauseProps) {
  const [reviewed, setReviewed] = useState<ReviewedSveltosProfile | null>(null)
  const reasonId = useId()
  const globalApiBase = useSyncExternalStore(subscribeApiBase, getApiBase, getApiBase)
  const normalizedExplicitApiBase = apiBase ? stripTrailingSlashes(apiBase) : undefined
  const resolvedApiBase = normalizedExplicitApiBase ?? globalApiBase

  const targetChanged = reviewed !== null && (
    reviewed.apiBase !== resolvedApiBase ||
    reviewed.profile.kind !== profile.kind ||
    reviewed.profile.namespace !== profile.namespace ||
    reviewed.profile.name !== profile.name
  )

  useEffect(() => {
    if (targetChanged) setReviewed(null)
  }, [targetChanged])

  const { uid, generation, deletionTimestamp, pauseAnnotationPresent } = profile
  const lifecycleDisabled = !uid || (Boolean(deletionTimestamp) && !pauseAnnotationPresent)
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
            if (buttonDisabled || !uid) return
            setReviewed({
              profile,
              uid,
              apiBase: resolvedApiBase,
              hasExplicitApiBase: Boolean(normalizedExplicitApiBase),
              connectionId: connectionHeaderValue(resolvedApiBase),
              pause: !pauseAnnotationPresent,
            })
          }}
        >
          {buttonDisabled ? <Lock className="h-3.5 w-3.5" aria-hidden /> : pauseAnnotationPresent ? <CirclePlay className="h-3.5 w-3.5" aria-hidden /> : <CirclePause className="h-3.5 w-3.5" aria-hidden />}
          {buttonLabel}
        </button>
      </Tooltip>
      {reviewed && !targetChanged && (
        <SveltosProfilePauseDialog
          reviewed={reviewed}
          recreated={reviewed.uid !== uid}
          changed={!reviewed.pause && generation !== reviewed.profile.generation}
          onWritten={onWritten}
          onConflict={onConflict}
          onOpenOwner={onOpenOwner}
          onClose={() => setReviewed(null)}
        />
      )}
    </>
  )
}

const MAX_WAITING_SHOWN = 5

/** Distinct recorded changes across the loaded targets. A lower bound: Sveltos does not record edits to the profile itself. */
function waitingChangeNotes(profile: SveltosProfilePauseData): string[] {
  // A target whose own cluster is paused stays paused when the profile resumes.
  const targets = (profile.targets?.items ?? []).filter(target => !target.clusterPausedReason)
  const labels = new Set<string>()
  let more = Boolean(profile.targets && profile.targets.total > profile.targets.items.length)
  for (const feature of targets.flatMap(target => target.pendingFeatures ?? [])) {
    const items = feature.items.items
    if (items.length === 0) labels.add(formatSveltosPendingFeature(feature))
    else items.forEach(item => labels.add(formatSveltosPendingItem(item)))
    if (feature.itemsTruncated || feature.items.total > items.length) more = true
  }
  if (labels.size === 0) return []
  const shown = [...labels].slice(0, MAX_WAITING_SHOWN)
  const rest = labels.size - shown.length
  const suffix = rest > 0 ? `; ${rest}${more ? ' or more' : ''} more` : more ? '; and possibly more' : ''
  return [
    `Waiting to deploy · ${shown.join('; ')}${suffix}`,
    'Edits made to the profile itself while it was paused also take effect and are not listed here.',
  ]
}

export interface SveltosProfilePauseDialogProps {
  reviewed: ReviewedSveltosProfile
  changed: boolean
  recreated?: boolean
  onWritten?: (result: SveltosPauseOutcome) => void
  onConflict?: () => void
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
  recreated,
  onWritten,
  onConflict,
  onOpenOwner,
  onClose,
  permissionDeniedReason,
  checkingPermissions = false,
}: SveltosProfilePauseDialogProps & {
  permissionDeniedReason?: string
  checkingPermissions?: boolean
}) {
  const { profile, pause, apiBase: boundApiBase, hasExplicitApiBase, connectionId: boundConnectionId } = reviewed
  const { kind, name, namespace, deletionTimestamp, syncMode, targetsNotEvaluated, delivery, hasClusterPausedTarget, hasNonRetriableFailure, reconciliationLabel } = profile
  const targetCount = delivery?.counts.total
  const kindPlural = kind === 'ClusterProfile' ? 'clusterprofiles' : 'profiles'
  const mutation = useSveltosProfilePause(pause, { hasExplicitApiBase, onWritten, onConflict })
  const { openOwner: openDefaultOwner } = useGitOpsDetailNav()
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
      deletionTimestamp,
    },
  }), [kind, name, namespace, profile.uid, profile.resourceVersion, profile.labels, profile.annotations, deletionTimestamp])

  const { guard } = useGitOpsWriteGuard({
    target: { kind, group: SVELTOS_CONFIG_GROUP, namespace, name },
    writes: GUARDED_WRITES,
    resource: guardResource,
    relationships: profile.relationships,
    relationshipsUnavailable: profile.relationships === undefined,
    checkLiveManager: true,
    apiBase: hasExplicitApiBase ? boundApiBase : undefined,
  })
  const guardKey = gitOpsWriteGuardKey(guard)
  const acked = Boolean(guardKey) && ackedKey === guardKey
  const guardOwner = guard?.owner
  const openGuardOwner = guardOwner
    ? () => (onOpenOwner ? onOpenOwner(guardOwner) : openDefaultOwner(guardOwner))
    : undefined

  const notes: string[] = []
  const recordedTargets = targetsNotEvaluated || targetCount === undefined ? undefined : `Last recorded targets · ${pluralize(targetCount, 'cluster')}`
  let effect: string
  if (pause) {
    effect = 'Sveltos stops acting on changes to this profile. What it already deployed stays in place.'
    if (recordedTargets) notes.push(recordedTargets)
    notes.push('Before Sveltos 1.19, clusters it already targets can still be retried and corrected for drift.')
  } else {
    if (profile.specSummary) {
      notes.push(`Target rule · ${formatSveltosCompactTargets(profile) ?? 'No selector or references configured'}`)
    }
    if (recordedTargets) notes.push(recordedTargets)
    if (!deletionTimestamp && syncMode !== 'DryRun') notes.push(...waitingChangeNotes(profile))
    if (deletionTimestamp) {
      effect = 'Remove the pause annotation so Sveltos can finish deleting this profile.'
    } else {
      effect = 'Sveltos starts acting on this profile again and re-evaluates which clusters it targets.'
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
      notes.push('Some ClusterSummaries report that their cluster is paused.')
    }
    if (hasNonRetriableFailure) {
      notes.push('Some features report a non-retrying failure.')
    }
  }
  if (reconciliationLabel) notes.push(`Reconciliation status · ${reconciliationLabel}`)
  const warnings: string[] = []
  if (recreated) warnings.push('This profile was recreated. Close this dialog and review the profile again.')
  else if (changed) warnings.push('This profile changed while this was open. Close this dialog and review the profile again.')

  return (
    <ActionConfirmDialog
      open
      onClose={onClose}
      onConfirm={() => {
        if (recreated || changed || permissionDeniedReason || checkingPermissions) return
        mutation.mutate(
          {
            kind: kindPlural,
            namespace,
            name,
            uid: reviewed.uid,
            generation: profile.generation,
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
      incompleteReason={recreated ? 'The profile was recreated' : changed ? 'The profile changed' : checkingPermissions ? 'Checking permissions…' : undefined}
    />
  )
}
