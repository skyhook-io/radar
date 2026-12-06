import { useState } from 'react'
import { CirclePause, CirclePlay } from 'lucide-react'
import {
  ActionConfirmDialog, GitOpsWriteWarning, canConfirmGitOpsWrite, gitOpsRouteForOwner, gitOpsWriteGuardKey,
  type GitOpsWrite, type SveltosClusterSummary, type SveltosProfile,
} from '@skyhook-io/k8s-ui'
import { SVELTOS_CONFIG_GROUP, SVELTOS_PAUSE_ANNOTATION } from '@skyhook-io/k8s-ui/components/gitops/sveltos'
import { pluralize } from '@skyhook-io/k8s-ui/utils/pluralize'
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

export function SveltosProfilePause({ profile, relationships, summaries }: {
  profile: SveltosProfile
  relationships?: Relationships
  summaries?: readonly SveltosClusterSummary[]
}) {
  const [reviewed, setReviewed] = useState<ReviewedProfile | null>(null)

  const { resourceVersion, deletionTimestamp } = profile.metadata
  const paused = profile.metadata.annotations?.[SVELTOS_PAUSE_ANNOTATION] != null
  return (
    <>
      <button
        type="button"
        className="btn-secondary inline-flex shrink-0 items-center gap-1.5 whitespace-nowrap px-2.5 py-1.5 text-xs font-medium disabled:cursor-not-allowed disabled:opacity-50"
        disabled={!resourceVersion || (!!deletionTimestamp && !paused)}
        onClick={() => resourceVersion && setReviewed({ profile, resourceVersion, pause: !paused })}
      >
        {paused ? <CirclePlay className="h-3.5 w-3.5" aria-hidden /> : <CirclePause className="h-3.5 w-3.5" aria-hidden />}
        {paused ? 'Resume' : 'Pause'}
      </button>
      {reviewed && (
        <ProfilePauseDialog
          reviewed={reviewed}
          relationships={relationships}
          summaries={summaries}
          changed={resourceVersion !== reviewed.resourceVersion}
          onClose={() => setReviewed(null)}
        />
      )}
    </>
  )
}

function ProfilePauseDialog({ reviewed, relationships, summaries, changed, onClose }: {
  reviewed: ReviewedProfile
  relationships?: Relationships
  summaries?: readonly SveltosClusterSummary[]
  changed: boolean
  onClose: () => void
}) {
  const { profile, resourceVersion, pause } = reviewed
  const { kind, spec, status } = profile
  const { name, namespace = '', deletionTimestamp } = profile.metadata
  const mutation = useSveltosProfilePause(pause)
  const navigate = useWorkspaceNavigate()
  const [ackedKey, setAckedKey] = useState('')
  const { guard } = useGitOpsWriteGuard({
    target: { kind, group: SVELTOS_CONFIG_GROUP, namespace, name },
    writes: GUARDED_WRITES,
    resource: profile,
    relationships,
    checkLiveManager: true,
  })
  const guardKey = gitOpsWriteGuardKey(guard)
  const acked = Boolean(guardKey) && ackedKey === guardKey
  const ownerRoute = guard?.owner ? gitOpsRouteForOwner(guard.owner) : null
  const count = status?.matchingClusters?.length
  const notes: string[] = []
  let effect: string
  if (pause) {
    effect = 'Pausing stops profile reconciliation. Profile edits and changes to which clusters match wait until you resume.'
    notes.push('Existing ClusterSummaries keep reconciling the last profile spec they received. Changes to ConfigMaps or Secrets that spec already references can still deploy. Retries and enabled drift correction continue.')
    if (count !== undefined) notes.push(`Last recorded targets · ${pluralize(count, 'cluster')}`)
  } else {
    if (deletionTimestamp) {
      effect = 'Resuming lets Sveltos finish deleting this profile and clean up.'
    } else {
      effect = 'Sveltos resumes matching clusters and reconciling in the profile’s sync mode.'
      if (spec?.syncMode === 'DryRun') notes.push('DryRun only reports a plan, including any cleanup.')
      else if (spec?.syncMode === 'OneTime') notes.push('OneTime skips updates to existing matching targets and can clean up former targets.')
      else notes.push('Sveltos can clean up former targets.')
    }
    if (summaries?.some(({ status }) => status?.reconciliationSuspended && status.suspensionReason === 'Cluster is paused')) {
      notes.push('Clusters whose summaries report a pause stay paused.')
    }
    if (summaries?.some(({ status }) => status?.featureSummaries?.some(feature => feature.status === 'FailedNonRetriable'))) {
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
        { kind: kind === 'ClusterProfile' ? 'clusterprofiles' : 'profiles', namespace, name, resourceVersion },
        { onSuccess: onClose },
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
