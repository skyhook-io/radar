import { accessReasonCopy, isRadarAccessReason } from '@skyhook-io/k8s-ui/utils/access-reason'
import { getGitOpsTool } from '@skyhook-io/k8s-ui/components/gitops/detail-helpers'
import type { AccessReason, ImpersonationCapability } from '@skyhook-io/k8s-ui/types'
import { gitOpsDenialMessage, type GitOpsPermission } from '@skyhook-io/k8s-ui/utils/gitops-permissions'
import type { RadarFeatureSupport } from './radarFeatures'

/**
 * Four answer forms: {allowed:true}, {allowed:false, denied:[…]},
 * {reason} (unknown after a failed or expired check; permit an attempt),
 * or {unsupported:true, reason}.
 */
export interface GitOpsActionCapability {
  allowed?: boolean
  /** Operations checked and denied; a denied read can hide later Flux source hops, so this may omit missing grants. */
  denied?: GitOpsPermission[]
  /** The action can't run on this object whatever the caller's role. */
  unsupported?: boolean
  reason?: string
  /** Why it's denied when the reason is Radar's, not the caller's role (constrained impersonation). */
  reasonCode?: AccessReason
}

export interface GitOpsActionCapabilities {
  /** Selective sync uses `sync`, hard refresh uses `refresh`, resource validation uses `validate`, and the Flux source chain uses `sync-with-source`. */
  actions: Record<string, GitOpsActionCapability>
}

const GITOPS_ACTION_KINDS = ['applications', 'gitrepositories', 'ocirepositories', 'helmrepositories', 'buckets', 'helmcharts', 'kustomizations', 'helmreleases', 'alerts']

export function isGitOpsActionTarget(kind: string, group: string | undefined): boolean {
  return GITOPS_ACTION_KINDS.includes(kind) && getGitOpsTool(kind, group) !== null
}

/** The per-action permissions to gate on; none for a Radar without the endpoint. */
export function gitOpsActionPermissions(
  support: RadarFeatureSupport,
  data: GitOpsActionCapabilities | undefined,
  unsupported: boolean,
): Record<string, GitOpsActionCapability> | undefined {
  if (support === 'unsupported' || unsupported) return undefined
  return data?.actions
}

export function gitOpsDisabledReasons(
  support: RadarFeatureSupport,
  data: GitOpsActionCapabilities | undefined,
  unsupported: boolean,
  impersonation?: ImpersonationCapability,
): Record<string, string | undefined> {
  const permissions = gitOpsActionPermissions(support, data, unsupported)
  return Object.fromEntries(Object.entries(permissions ?? {}).map(([action, capability]) => [action,
    capability.allowed === false
      ? isRadarAccessReason(capability.reasonCode)
        ? accessReasonCopy(capability.reasonCode, impersonation)
        : gitOpsDenialMessage(capability.denied ?? [])
      : capability.unsupported ? capability.reason : undefined,
  ]))
}
