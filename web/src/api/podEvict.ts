import {
  isTypedReviewExecuteResult,
  isTypedReviewPreview,
  type PodEvictExecuteResult,
  type PodEvictPreview,
  type ReviewedActionsCapability,
} from '@skyhook-io/k8s-ui'
import { ApiError, fetchJSON } from './client'
import { connectionHeaders } from './connectionBinding'

export const POD_EVICT_ACTION_ID = 'core/Pod/evict' as const
const SUPPORTED_REVIEWED_CONTRACT_VERSION = 1

/**
 * Reports whether the connected Radar advertises the typed `core/Pod/evict`
 * reviewed action under the supported wire contract version. Older agents that
 * omit `reviewedActions` return false.
 */
export function supportsPodEvictAction(
  reviewedActions: ReviewedActionsCapability | undefined,
): boolean {
  return (
    reviewedActions?.contractVersion === SUPPORTED_REVIEWED_CONTRACT_VERSION &&
    Array.isArray(reviewedActions.actions) &&
    reviewedActions.actions.includes(POD_EVICT_ACTION_ID)
  )
}

function podEvictPath(namespace: string, podName: string, stage: 'preview' | 'execute'): string {
  return `/resource-actions/core/Pod/${encodeURIComponent(namespace)}/${encodeURIComponent(podName)}/${stage}`
}

/**
 * Fetches a live read-only eviction preview for a Pod.
 * The returned reviewToken stays ephemeral in memory and is never logged or persisted.
 */
export async function previewPodEvict(
  namespace: string,
  podName: string,
  connection: string | undefined,
): Promise<PodEvictPreview> {
  const raw = await fetchJSON<unknown>(podEvictPath(namespace, podName, 'preview'), {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', ...connectionHeaders(connection) },
    body: JSON.stringify({ action: 'evict' }),
  })
  if (
    !isTypedReviewPreview(raw) ||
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
 * Submits a single reviewed Pod eviction bound to the live preview's UID and
 * reviewToken. Omits `requireUserIdentity` for standalone user interaction.
 */
export async function executePodEvict(
  namespace: string,
  podName: string,
  connection: string | undefined,
  request: { uid: string; reviewToken: string },
): Promise<PodEvictExecuteResult> {
  const raw = await fetchJSON<unknown>(podEvictPath(namespace, podName, 'execute'), {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', ...connectionHeaders(connection) },
    body: JSON.stringify({
      action: 'evict',
      uid: request.uid,
      reviewToken: request.reviewToken,
    }),
  })
  if (
    !isTypedReviewExecuteResult(raw) ||
    raw.actionId !== POD_EVICT_ACTION_ID ||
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
