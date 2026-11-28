// The client half of the reviewed-action contract shared by workspace
// integrations. A capability says
// whether an action is offered and why not; a request carries the context,
// object UID and facts the user confirmed, and the server refuses it with a
// stable code when any of them no longer holds.

import { formatGrant, type Grant, type ActionConfirmResult } from '@skyhook-io/k8s-ui'
import { ApiError } from './client'
import { isRadarFeatureUnsupported } from './radarFeatures'

export interface ActionCapability {
  allowed: boolean
  reason?: string
  reasonCode?: string
  /** `unknown`: the permission check itself failed; the apiserver decides on submit. */
  permission: 'allowed' | 'denied' | 'unknown'
  grant?: Grant
}

export interface ActionRequest<Facts extends object = object, Params extends object = object> {
  reviewedContext: string
  uid: string
  facts: Facts
  params?: Params
}

/**
 * Refusals every action family shares. An integration adds its own codes by
 * widening the type parameter of actionErrorCode.
 */
export type ActionErrorCode = 'context_changed' | 'changed' | 'blocked' | 'partial' | 'unavailable' | 'outcome_unknown'

// A request that timed out or lost its connection may have been applied by the
// apiserver anyway. A 503 without a code is just as uncertain: an Envoy-based
// ingress (Istio, Contour, Gateway API implementations) answers 503 when the
// upstream connection reset after it forwarded the request. Radar's own
// refusals before any write carry the code `unavailable`.
const AMBIGUOUS_STATUSES = new Set([500, 502, 503, 504])

export function actionErrorCode<C extends string = ActionErrorCode>(err: unknown): C | ActionErrorCode | undefined {
  if (!err || isRadarFeatureUnsupported(err)) return undefined
  if (!(err instanceof ApiError)) return 'outcome_unknown'
  const code = err.data?.code
  if (typeof code === 'string') return code as C
  // The connection check refuses before any handler runs, under the server's
  // general error_code field.
  const refusal = err.data?.error_code
  if (refusal === 'context_changed') return 'context_changed'
  if (refusal === 'cluster_unavailable') return 'unavailable'
  if (refusal === 'workload_action_unconfirmed') return 'outcome_unknown'
  return AMBIGUOUS_STATUSES.has(err.status) ? 'outcome_unknown' : undefined
}

/**
 * Confirm stays locked when the last attempt may have taken effect (unknown)
 * or partly did (partial): repeating it would act on a target that moved.
 */
export function actionOutcomeLocked(err: unknown): boolean {
  const code = actionErrorCode(err)
  return code === 'outcome_unknown' || code === 'partial'
}

export function actionDialogResult(
  error: Error | null | undefined,
  titles: { error?: string; unknown?: string; partial?: string } = {},
): ActionConfirmResult | undefined {
  if (!error) return undefined
  const code = actionErrorCode(error)
  const state = code === 'outcome_unknown' ? 'unknown' : code === 'partial' ? 'partial' : 'error'
  return { state, message: error.message, title: state === 'error' ? titles.error : state === 'partial' ? titles.partial : titles.unknown }
}

/** The mutations a `partial` refusal reports as already done. */
export function actionCompleted(err: unknown): string[] {
  if (!(err instanceof ApiError) || err.data?.code !== 'partial') return []
  const done = err.data.completed
  return Array.isArray(done) ? done.filter((d): d is string => typeof d === 'string') : []
}

/** Why an action is not offered, or undefined when it is. */
export function capabilityReason(cap: ActionCapability): string | undefined {
  if (cap.allowed) return undefined
  if (cap.reason) return cap.reason
  return cap.permission === 'denied' ? `Your account may not do this (${formatGrant(cap.grant) ?? 'permission denied'})` : 'Not available'
}
