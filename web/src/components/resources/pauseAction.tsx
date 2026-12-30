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
import { useCloudRole } from '../../api/client'
import { useCapabilitiesContext } from '../../contexts/CapabilitiesContext'
import { useGitOpsWriteGuard } from '../../hooks/useGitOpsWriteGuard'
import { useWorkspaceNavigate } from '../workspace/useWorkspaceNavigate'
import { radarRefusalCopy } from './KueueWorkloadActiveAction'

/**
 * What a Radar Cloud user can do about a missing permission the Helm chart can
 * give Owners. Undefined when Radar's own roles don't decide access here.
 */
export function useOwnerGrantHint(id: string, name: string, permission: string, namespacedOnly?: string): string | undefined {
  const { role } = useCloudRole()
  const { deployment, ownerAccess, ownerAccessSetup: setup, impersonation } = useCapabilitiesContext()
  // A chart from before this setup existed reports none. People's own
  // Kubernetes credentials decide when there is no impersonation either.
  const managed = setup ? setup.mode === 'standard' || setup.mode === 'custom-owner' : !!impersonation
  if (deployment?.mode !== 'cloud' || !role || !managed) return undefined
  if (namespacedOnly && setup?.namespaceScoped !== false) {
    const scope = setup?.namespaceScoped
      ? `With rbac.namespaces set, the ${name} switch covers only ${namespacedOnly}.`
      : `A Helm chart upgrade can give Owners ${name} access to this resource only if rbac.namespaces is unset.`
    return `${scope} Ask a cluster admin to grant ${permission} cluster-wide.`
  }
  if (role !== 'owner') return `Ask an Owner, or a cluster admin who can grant ${permission}.`
  if (ownerAccess?.includes(id)) return `Check the ${name} switch in Clusters → Manage access.`
  const reason = setup?.blocked?.[id]
  if (!reason) return `This cluster’s Radar install is too old to give Owners ${name} access. Upgrade it with its Helm chart: a one-click upgrade changes only the image.`
  if (reason === 'helm') return `To give Owners ${name} access, set cloud.defaultRbac.integrationWrite.${id}.owner to true in Radar’s Helm values.`
  return `Clusters → Manage access shows what Owners need for ${name}.`
}

export function pauseAccessReason(
  answer: ResourceActionAccessResponse | undefined,
  failed: boolean,
  sharedServiceAccount: boolean,
  verb: string,
  kind: string,
  resource: string,
  group: string,
  hint?: string,
) {
  if (answer?.access === 'denied') {
    return radarRefusalCopy(answer) ?? (sharedServiceAccount
      ? `Radar’s ServiceAccount can’t change ${kind}s. Ask a cluster admin to grant it get and patch on ${resource}.${group} (Helm value rbac.additionalRules).`
      : `You don’t have permission to ${verb} this ${kind}. ${hint ?? `It needs get and patch on ${resource}.${group}.`}`)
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
