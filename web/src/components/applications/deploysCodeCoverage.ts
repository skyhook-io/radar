import { workloadHistoryBoundary, type WorkloadHistoryCoverage } from '@skyhook-io/k8s-ui/utils/workload-history-notes'

// Radar records running-code changes only for these workload kinds; an app
// with any other workload can have code changes Deploys never lists.
const CODE_TRACKED_KINDS = new Set(['Deployment', 'StatefulSet', 'DaemonSet'])

export function codeTrackedWorkload(w: { kind: string; group?: string }): boolean {
  return CODE_TRACKED_KINDS.has(w.kind) && (w.group ?? 'apps') === 'apps'
}

/** Every workload of the app has its running-code changes recorded. */
export function allWorkloadsCodeTracked(workloads: Array<{ kind: string; group?: string }>): boolean {
  return workloads.length > 0 && workloads.every(codeTrackedWorkload)
}

/**
 * Local Radar: the time from which every tracked workload's code changes are
 * held, or null when any workload's history isn't dated. An absent coverage
 * (complete, or an older Radar that doesn't say) dates nothing, and a
 * workload's history counts only once read.
 */
export function localCodeRecordedFrom(coverages: Array<{ read: boolean; coverage?: WorkloadHistoryCoverage }>): number | null {
  if (coverages.length === 0) return null
  let from = -Infinity
  for (const c of coverages) {
    if (!c.read) return null
    const boundary = workloadHistoryBoundary(c.coverage)
    if (!boundary) return null
    from = Math.max(from, boundary.atMs)
  }
  return from
}

/**
 * Retained store: rows are held from the later of the range the host loaded
 * and the oldest event the store holds (when it says).
 */
export function retainedCodeRecordedFrom(rangeStartMs: number, storeStartMs?: number): number {
  return storeStartMs != null && Number.isFinite(storeStartMs) ? Math.max(rangeStartMs, storeStartMs) : rangeStartMs
}
