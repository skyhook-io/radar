import type { AccessAnswer, AccessReason, Capabilities, CeilingNeed, ImpersonationCapability, WorkloadWritePermissions } from '../types'

export const RADAR_CEILING_COPY = 'Not enabled for Radar on this cluster'
export const IMPERSONATION_UNAVAILABLE_COPY = "Constrained impersonation isn't available on this cluster: it needs Kubernetes 1.36 or later, or the feature gate turned on."
const IDENTITY_UNSUPPORTED_COPY = "Your account can't be used through Radar on this cluster"
export const RADAR_DISABLED_COPY = 'Turned off on this Radar by its operator'

/** Copy for why an action isn't available through Radar. */
export function accessReasonCopy(reason: AccessReason | undefined, impersonation?: ImpersonationCapability, need?: CeilingNeed): string | undefined {
  switch (reason) {
    case 'radar_ceiling':
      return need ? `${RADAR_CEILING_COPY}: needs ${need.capabilities.join(' and ')}${need.namespace ? ` in ${need.namespace}` : ''}.` : RADAR_CEILING_COPY
    case 'identity_unsupported':
      return IDENTITY_UNSUPPORTED_COPY
    case 'user_denied':
      return "You don't have permission"
    case 'check_failed':
      return "Couldn't check permissions"
    case 'impersonation_unavailable':
      return impersonation?.message || IMPERSONATION_UNAVAILABLE_COPY
    case 'radar_disabled':
      return RADAR_DISABLED_COPY
    default:
      return undefined
  }
}

/** True for reasons that come from how Radar runs, not from the user's own permissions. */
export function isRadarAccessReason(reason: AccessReason | undefined): boolean {
  return reason === 'radar_ceiling' || reason === 'identity_unsupported' || reason === 'impersonation_unavailable' || reason === 'radar_disabled'
}

/** The reason a capability ("exec", "workloadWrites.deployments") is off, if the server gave one. */
export function capabilityReason(caps: Pick<Capabilities, 'reasons'> | undefined, key: string): AccessReason | undefined {
  return caps?.reasons?.[key]
}

/**
 * Copy to show on a control disabled by a capability, only when the reason is
 * about Radar (ceiling, unsupported account, unavailable check). A plain user
 * denial keeps the control's existing behaviour.
 */
export function radarCapabilityCopy(caps: Pick<Capabilities, 'reasons' | 'needs' | 'impersonation'> | undefined, key: string): string | undefined {
  const reason = capabilityReason(caps, key)
  return isRadarAccessReason(reason) ? accessReasonCopy(reason, caps?.impersonation, caps?.needs?.[key]) : undefined
}

/**
 * The workload writes to offer: the allowed ones, plus the ones refused for a
 * Radar-side reason, which show disabled with that reason instead of
 * disappearing like a plain user denial.
 */
export function offeredWorkloadWrites(writes: WorkloadWritePermissions | undefined, caps: Pick<Capabilities, 'reasons' | 'impersonation'> | undefined): WorkloadWritePermissions | undefined {
  const blocked = Object.keys(caps?.reasons ?? {})
    .filter(key => key.startsWith('workloadWrites.') && radarCapabilityCopy(caps, key))
    .map(key => key.slice('workloadWrites.'.length) as keyof WorkloadWritePermissions)
  if (!writes || blocked.length === 0) return writes
  return { ...writes, ...Object.fromEntries(blocked.map(key => [key, true])) }
}

/** Copy for an access answer the user can't act on; undefined when allowed or unknown. */
export function deniedAccessCopy(answer: AccessAnswer | undefined, impersonation?: ImpersonationCapability): string | undefined {
  if (!answer || answer.allowed !== false) return undefined
  return accessReasonCopy(answer.reasonCode ?? 'user_denied', impersonation)
}

export type ImpersonationNotice =
  | { kind: 'unavailable'; message: string }
  | { kind: 'legacy-supported'; message: string }

export const LEGACY_SUPPORTED_COPY = 'This cluster supports constrained impersonation, which caps what Radar can do as each user. Radar still uses legacy impersonation.'

/** Picks the one impersonation notice to show, or null. */
export function impersonationNotice(impersonation: ImpersonationCapability | undefined): ImpersonationNotice | null {
  if (!impersonation) return null
  if (impersonation.mode === 'constrained') {
    if (impersonation.available === false) {
      return { kind: 'unavailable', message: impersonation.message || IMPERSONATION_UNAVAILABLE_COPY }
    }
    return null
  }
  if (impersonation.mode === 'legacy' && impersonation.clusterSupportsConstrained) {
    return { kind: 'legacy-supported', message: LEGACY_SUPPORTED_COPY }
  }
  return null
}
