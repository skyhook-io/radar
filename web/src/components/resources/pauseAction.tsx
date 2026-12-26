import { useState } from 'react'
import {
  GitOpsWriteWarning,
  canConfirmGitOpsWrite,
  gitOpsWriteGuardKey,
  gitOpsRouteForOwner,
  type GitOpsWrite,
  type GitOpsWriteTarget,
  type ResourceActionAccessResponse,
} from '@skyhook-io/k8s-ui'
import { useGitOpsWriteGuard } from '../../hooks/useGitOpsWriteGuard'
import { useWorkspaceNavigate } from '../workspace/useWorkspaceNavigate'
import { radarRefusalCopy } from './KueueWorkloadActiveAction'

export function pauseAccessReason(
  answer: ResourceActionAccessResponse | undefined,
  failed: boolean,
  sharedServiceAccount: boolean,
  verb: string,
  kind: string,
  resource: string,
  group: string,
) {
  if (answer?.access === 'denied') {
    return radarRefusalCopy(answer) ?? (sharedServiceAccount
      ? `Radar’s ServiceAccount can’t change ${kind}s. Ask a cluster admin to grant it get and patch on ${resource}.${group} (Helm value rbac.additionalRules).`
      : `You don’t have permission to ${verb} this ${kind}. It needs get and patch on ${resource}.${group}.`)
  }
  if (answer?.access === 'allowed') return undefined
  return answer || failed ? `Couldn’t check your permission to ${verb} this ${kind}.` : 'Checking your permission…'
}

export function usePauseGuard(target: GitOpsWriteTarget, changes: string[], annotations = changes) {
  const navigate = useWorkspaceNavigate()
  const [acknowledgedKey, setAcknowledgedKey] = useState('')
  const paths = (keys: string[]) => keys.map((key) => `metadata.annotations["${key}"]`)
  const writes: GitOpsWrite[] = [{ scope: 'metadata', paths: paths(changes) }]
  const { guard } = useGitOpsWriteGuard({ target, writes, evidencePaths: paths(annotations) })
  const guardKey = gitOpsWriteGuardKey(guard)
  const acknowledged = guardKey !== '' && acknowledgedKey === guardKey
  const ownerRoute = guard?.owner ? gitOpsRouteForOwner(guard.owner) : null

  return {
    guard: guard ? (
      <GitOpsWriteWarning
        guard={guard}
        acknowledged={acknowledged}
        onAcknowledgedChange={(value) => setAcknowledgedKey(value ? guardKey : '')}
        onOpenOwner={ownerRoute ? () => navigate(ownerRoute) : undefined}
        onOpenManager={(owner) => navigate(gitOpsRouteForOwner(owner))}
      />
    ) : null,
    guardSatisfied: guard ? canConfirmGitOpsWrite(guard, acknowledged) : false,
  }
}
