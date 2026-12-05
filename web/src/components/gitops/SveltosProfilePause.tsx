import { useState } from 'react'
import { CirclePause, CirclePlay } from 'lucide-react'
import {
  ActionConfirmDialog, GitOpsWriteWarning, canConfirmGitOpsWrite, gitOpsRouteForOwner,
  type GitOpsWrite, type SveltosProfile,
} from '@skyhook-io/k8s-ui'
import { SVELTOS_CONFIG_GROUP, SVELTOS_PAUSE_ANNOTATION, isSveltosPauseSuspension } from '@skyhook-io/k8s-ui/components/gitops/sveltos'
import { useSveltosProfilePause } from '../../api/resourceActions'
import { useGitOpsWriteGuard } from '../../hooks/useGitOpsWriteGuard'
import type { Relationships } from '../../types'
import { useWorkspaceNavigate } from '../workspace/useWorkspaceNavigate'

const PAUSE_PATH = `metadata.annotations["${SVELTOS_PAUSE_ANNOTATION}"]`
const GUARDED_WRITES: GitOpsWrite[] = [{ scope: 'metadata', paths: [PAUSE_PATH] }]

interface ReviewedProfile {
  profile: SveltosProfile
  resourceVersion: string
  pause: boolean
}

export function SveltosProfilePause({ profile, relationships }: {
  profile: SveltosProfile
  relationships?: Relationships
}) {
  const [reviewed, setReviewed] = useState<ReviewedProfile | null>(null)

  const { resourceVersion, deletionTimestamp } = profile.metadata
  const paused = profile.metadata.annotations?.[SVELTOS_PAUSE_ANNOTATION] != null
  return (
    <>
      <button
        type="button"
        className="btn-secondary inline-flex shrink-0 items-center gap-1.5 whitespace-nowrap px-2.5 py-1.5 text-xs font-medium disabled:cursor-not-allowed disabled:opacity-50"
        disabled={!resourceVersion || !!deletionTimestamp}
        onClick={() => resourceVersion && setReviewed({ profile, resourceVersion, pause: !paused })}
      >
        {paused ? <CirclePlay className="h-3.5 w-3.5" aria-hidden /> : <CirclePause className="h-3.5 w-3.5" aria-hidden />}
        {paused ? 'Resume' : 'Pause'}
      </button>
      {reviewed && (
        <ProfilePauseDialog
          reviewed={reviewed}
          relationships={relationships}
          changed={resourceVersion !== reviewed.resourceVersion}
          onClose={() => setReviewed(null)}
        />
      )}
    </>
  )
}

function ProfilePauseDialog({ reviewed, relationships, changed, onClose }: {
  reviewed: ReviewedProfile
  relationships?: Relationships
  changed: boolean
  onClose: () => void
}) {
  const { profile, resourceVersion, pause } = reviewed
  const { kind, status } = profile
  const { name, namespace = '' } = profile.metadata
  const mutation = useSveltosProfilePause(pause)
  const navigate = useWorkspaceNavigate()
  const [acked, setAcked] = useState(false)
  const { guard } = useGitOpsWriteGuard({
    target: { kind, group: SVELTOS_CONFIG_GROUP, namespace, name },
    writes: GUARDED_WRITES,
    resource: profile,
    relationships,
    checkLiveManager: true,
  })
  const ownerRoute = guard?.owner ? gitOpsRouteForOwner(guard.owner) : null
  const count = status?.matchingClusters?.length
  const effect = pause
    ? `Pausing ${name} stops Sveltos applying changes to this profile${count === undefined ? ' across matching clusters' : ` across ${count} ${count === 1 ? 'cluster' : 'clusters'}`}.`
    : 'Sveltos applies the current profile to every matching cluster.'
  const warnings: string[] = []
  if (changed) warnings.push('This profile changed while this was open. Close this dialog and review the profile again.')
  if (!pause && status?.reconciliationSuspended && !isSveltosPauseSuspension(status.suspensionReason)) {
    warnings.push(status.suspensionReason
      ? `Resuming won’t clear the controller’s suspension. Sveltos reports: ${status.suspensionReason}`
      : 'The controller reports a suspension with no reason. Removing the pause annotation may leave reconciliation suspended.')
  }

  return (
    <ActionConfirmDialog
      open
      onClose={onClose}
      onConfirm={() => mutation.mutate(
        { kind: kind === 'ClusterProfile' ? 'clusterprofiles' : 'profiles', namespace, name, resourceVersion },
        { onSuccess: onClose },
      )}
      title={pause ? `Pause ${name}?` : `Resume ${name}?`}
      subject={{ kind, namespace, name }}
      effect={effect}
      notes={pause ? [
        'Clusters keep what they have. Sveltos keeps retrying work and correcting drift where enabled, using the last configuration each cluster received.',
        'Profile edits and newly matching clusters wait until you resume. Clusters that stop matching keep their deployed resources until then.',
      ] : []}
      warnings={warnings}
      guard={guard ? (
        <GitOpsWriteWarning
          guard={guard}
          acknowledged={acked}
          onAcknowledgedChange={setAcked}
          onOpenOwner={ownerRoute ? () => navigate(ownerRoute) : undefined}
          onOpenManager={owner => navigate(gitOpsRouteForOwner(owner))}
        />
      ) : null}
      guardSatisfied={guard ? canConfirmGitOpsWrite(guard, acked) : false}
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
