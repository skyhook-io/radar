import type { RightsizingRow } from '../../types/rightsizing'

export function currentPodEvidenceLabel(reason?: string): string | undefined {
  if (reason === 'scaled_to_zero') return 'No current replicas'
  if (reason === 'pod_resize_infeasible') return 'In-place resize infeasible'
  if (reason === 'pod_resize_error') return 'In-place resize error'
  if (reason === 'pod_resize_pending') return 'In-place resize pending'
  if (reason === 'current_replicas_unverified') return 'Current replicas unverified'
  if (reason === 'cluster_scope_required') return 'Prometheus cluster scope needed'
  if (reason === 'current_pod_samples_missing') return 'Current Pod samples missing'
}

const reasonText: Record<string, string> = {
  request_within_fit_range: 'Keep the current request. Radar suggests a reduction only when the demand-based target is at least 30% below the current request and the rounded recommendation is lower.',
  pod_resize_infeasible: 'At least one live Pod has an infeasible in-place resource resize. Adjust the requested resize, check node capacity or policy, or recreate the Pod, then scan again.',
  pod_resize_error: 'At least one live Pod encountered a runtime error while applying an in-place resource resize. Check kubelet logs and Pod events, raise the target limit if it is below current usage, or recreate the Pod, then scan again.',
  pod_resize_pending: 'At least one live Pod has a deferred or in-progress in-place resource resize. Wait for the resize to settle, then scan again.',
  current_replicas_unverified: 'Radar could not verify every current replica. Check that the Pods are Ready and match the workload template, then scan again.',
  cluster_scope_required: "This metrics store doesn't say which Kubernetes cluster its samples come from. Configure the Prometheus cluster scope to size CloudNativePG Clusters.",
  current_pod_samples_missing: 'No interval matched all current replicas by Pod UID. Check that cAdvisor retains Pod UIDs in its id label, or configure the Prometheus cluster scope to use workload history.',
  insufficient_history: 'At least six hours of samples are required before suggesting a request.',
  hpa_managed: 'This request affects the horizontal autoscaler.',
  hpa_evidence_unavailable:
    'Radar could not verify HPA ownership. Check permission to list HorizontalPodAutoscalers in this namespace.',
  oom_evidence: 'A lower memory request is withheld because OOM evidence exists.',
  oom_evidence_unavailable:
    'Radar could not verify recent OOM history, so it withheld a lower memory request.',
  recommended_request_exceeds_limit:
    'The evidence-based request would exceed the current limit; review the limit first.',
  requests_exceed_pod_limit:
    "Together with the other containers' requests and suggested increases, this request would take the pod above its pod-level limit (spec.resources), which Kubernetes rejects. Decide how to split the limit between containers, or raise the pod limit.",
  below_shared_buffers:
    'Usage alone would suggest less, but CloudNativePG refuses a memory request below shared_buffers. Lower shared_buffers first if the database can spare it.',
  scaled_to_zero: 'This workload currently has no replicas.',
  cpu_peak_unavailable: 'CPU peak usage is unavailable. Review bursts before lowering the request.',
  qos_unavailable: 'Radar could not verify the QoS class of the current pods.',
  guaranteed_qos: 'At least one current Pod has Guaranteed QoS. Review requests and limits together to preserve that class.',
  low_confidence_reduction:
    'Too few measurements cover this window to recommend reducing the request.',
  bursty_reduction: 'CPU usage has short peaks.',
  throttled_reduction: 'The container is CPU throttled.',
  current_pod_oom: 'A current pod reported an out-of-memory termination.',
  oom_in_window: 'There is evidence of an out-of-memory termination during the window.',
  limit_conflict: 'The suggestion conflicts with the resource limit.',
  recommendation_withheld: 'Safety evidence is incomplete.',
  pod_level_request: 'The pod sets a shared resource request.',
}

export function rowReviewReasons(row: RightsizingRow, reasons: string[] = []): string[] {
  const limitReason = row.recommendationReason
  if (limitReason !== 'requests_exceed_pod_limit' && limitReason !== 'recommended_request_exceeds_limit')
    return reasons
  return reasons.map((reason) => reason === 'limit_conflict' ? limitReason : reason)
}

export function explainRightsizingReasons(
  reasons: string[],
  resource?: RightsizingRow['resource'],
): string {
  return [...new Set(reasons)]
    .filter((reason) => reason !== 'recommendation_withheld' || !reasons.some((r) => r === 'hpa_evidence_unavailable' || r === 'oom_evidence_unavailable'))
    .map((reason) => {
      if (resource && reason === 'hpa_managed')
        return `The HPA manages ${resource}; review its target before changing this request.`
      return reasonText[reason] ?? reason.replaceAll('_', ' ')
    })
    .join(' ')
}
