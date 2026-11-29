import {
  isActionExecuteResult,
  isActionPreview,
  type PodEvictExecuteResult,
  type PodEvictPreview,
  type ReviewedActionsCapability,
} from '@skyhook-io/k8s-ui'
import { ApiError, fetchJSON } from './client'
import { connectionHeaders } from './connectionBinding'

export const POD_EVICT_ACTION_ID = 'core/Pod/evict' as const
const SUPPORTED_CONTRACT_VERSION = 1

/**
 * Reports whether the connected Radar advertises the `core/Pod/evict`
 * resource action under the supported wire contract version. Older agents that
 * omit `reviewedActions` return false.
 */
export function supportsPodEvictAction(
  reviewedActions: ReviewedActionsCapability | undefined,
): boolean {
  return (
    reviewedActions?.contractVersion === SUPPORTED_CONTRACT_VERSION &&
    Array.isArray(reviewedActions.actions) &&
    reviewedActions.actions.includes(POD_EVICT_ACTION_ID)
  )
}

/**
 * Fetches a live read-only eviction preview for a Pod.
 * The returned previewToken stays ephemeral in memory and is never logged or persisted.
 */
export async function previewPodEvict(
  namespace: string,
  podName: string,
  connection: string | undefined,
): Promise<PodEvictPreview> {
  const raw = await fetchJSON<unknown>('/resource-actions/preview', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', ...connectionHeaders(connection) },
    body: JSON.stringify({
      actionId: POD_EVICT_ACTION_ID,
      target: { namespace, name: podName },
    }),
  })
  if (
    !isActionPreview(raw) ||
    raw.actionId !== POD_EVICT_ACTION_ID ||
    raw.target.group !== '' ||
    raw.target.kind !== 'Pod' ||
    raw.target.namespace !== namespace ||
    raw.target.name !== podName
  ) {
    throw new ApiError('Radar returned an invalid or mismatched Pod eviction preview.', 502)
  }
  return raw
}

/**
 * Submits a single Pod eviction bound to the live preview's UID and
 * previewToken. Omits `requireUserIdentity` for standalone user interaction.
 */
export async function executePodEvict(
  namespace: string,
  podName: string,
  connection: string | undefined,
  request: { uid: string; previewToken: string },
): Promise<PodEvictExecuteResult> {
  const raw = await fetchJSON<unknown>('/resource-actions/execute', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', ...connectionHeaders(connection) },
    body: JSON.stringify({
      actionId: POD_EVICT_ACTION_ID,
      target: { namespace, name: podName },
      review: {
        uid: request.uid,
        token: request.previewToken,
      },
    }),
  })
  if (
    !isActionExecuteResult(raw) ||
    raw.actionId !== POD_EVICT_ACTION_ID ||
    raw.outcome !== 'accepted' ||
    raw.target.group !== '' ||
    raw.target.kind !== 'Pod' ||
    raw.target.namespace !== namespace ||
    raw.target.name !== podName ||
    raw.target.uid !== request.uid ||
    raw.result.accepted !== true
  ) {
    throw new ApiError(
      'Radar did not confirm whether Kubernetes accepted the eviction for this Pod. Inspect the live Pod before taking further action.',
      502,
      { error_code: 'workload_action_unconfirmed' },
    )
  }
  return raw
}
