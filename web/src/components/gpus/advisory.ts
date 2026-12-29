import type { GPUAdvisoriesResponse, GPUAdvisoryClassSplit, GPUAdvisoryRow } from '../../api/gpus'
import { BUILTIN_WORKLOAD_GROUPS } from '@skyhook-io/k8s-ui/utils/extended-resources'
import { formatUpdatedAgo } from '@skyhook-io/k8s-ui'
import { relatedResourcePath } from '../../utils/navigation'

export function advisoryWindowLabel(advisory: Pick<GPUAdvisoriesResponse, 'windowSeconds'>): string {
  return `${Math.round(advisory.windowSeconds / 3600)}h`
}

export function advisoryRuleSentence(advisory: Pick<GPUAdvisoriesResponse, 'windowSeconds' | 'thresholdPercent'>): string {
  return `Compute-quiet: GPU activity p95 under ${advisory.thresholdPercent}% for ${advisoryWindowLabel(advisory)} (DCGM)`
}

const REASON_LABELS: Record<string, string> = {
  window_incomplete: 'under 24h of readings',
  no_pod_uid: 'no Pod UID on readings',
  serving: 'inference server',
  serving_unknown: "couldn't be checked for an inference server",
  not_evaluated: 'not read yet',
  evaluation_expired: 'reading expired',
  no_reading: 'not in node read',
  terminating: 'Pod terminating',
  stale: 'stale readings',
  sample_gap: 'gap in readings',
  sharing_unknown: 'sharing unconfirmed',
  sharing_changed: 'sharing changed',
  pod_label_only: 'matched by Pod name only',
  device_only: 'not attributed to the Pod',
  device_unknown: 'GPU not identified',
  pod_recreated: 'Pod recreated',
  migrated: 'Pod moved',
  access_denied: 'outside your access',
  mig: 'shared GPU',
  time_sliced: 'shared GPU',
  mps: 'shared GPU',
  hami: 'shared GPU',
  dra: 'shared GPU',
  no_dcgm_series: 'no DCGM Exporter metrics',
  no_series_for_target: 'no readings',
  prometheus_unavailable: 'Prometheus not connected',
  query_failed: 'read failed',
  scope_unprovable: 'cluster not proven',
  pod_cache_scoped: 'Radar watches some namespaces only',
  activity_above_threshold: 'active',
}

export function advisoryReasonLabel(reason: string | undefined): string {
  if (!reason) return 'not judged'
  return REASON_LABELS[reason] ?? reason.replace(/_/g, ' ')
}

/** Not-judged GPUs per reason label, largest first; labels that share words are merged. */
function notJudgedReasons(byReason: Record<string, number>): { label: string; count: number }[] {
  const merged = new Map<string, number>()
  for (const [reason, count] of Object.entries(byReason)) {
    if (count <= 0) continue
    const label = advisoryReasonLabel(reason)
    merged.set(label, (merged.get(label) ?? 0) + count)
  }
  return [...merged].map(([label, count]) => ({ label, count })).sort((a, b) => b.count - a.count || a.label.localeCompare(b.label))
}

/**
 * Every not-judged reason the caller's GPUs carry: from the class split, or
 * from the response's own counts when the caller cannot list Nodes.
 */
function reasonCounts(advisory: GPUAdvisoriesResponse): Record<string, number> {
  const out: Record<string, number> = {}
  if (advisory.classes.length > 0) {
    for (const c of advisory.classes) {
      for (const [reason, count] of Object.entries(c.notJudgedByReason)) out[reason] = (out[reason] ?? 0) + count
    }
    return out
  }
  return advisory.notJudgedByReason ?? out
}

const NON_DCGM_REASONS = new Set(['no_dcgm_series', 'not_evaluated', 'terminating', 'prometheus_unavailable', 'pod_cache_scoped'])

function hasAnyDCGMTelemetry(advisory: GPUAdvisoriesResponse, counts: Record<string, number>): boolean {
  if (advisory.coverage.judged > 0 || advisory.computeQuietGpus > 0) return true
  return Object.entries(counts).some(([reason, count]) => count > 0 && !NON_DCGM_REASONS.has(reason))
}

/** True when Prometheus is reachable and every reported GPU lacks DCGM Exporter metrics (exporter not installed). */
export function advisoryAllMissingDCGM(advisory: GPUAdvisoriesResponse): boolean {
  if (advisory.status !== 'available') return false
  const counts = reasonCounts(advisory)
  return (counts.no_dcgm_series ?? 0) > 0 && !hasAnyDCGMTelemetry(advisory, counts)
}

/**
 * Actionable DCGM configuration hints for Needs attention:
 * - podUID: DCGM Exporter is sending GPU metrics without --kubernetes-enable-pod-uid.
 * - noDCGM: partial coverage only (some GPUs report DCGM, others don't — broken DaemonSet).
 *   Zero DCGM across all GPUs is shown quietly on the Allocation card instead.
 */
export function advisorySetupHints(advisory: GPUAdvisoriesResponse): { podUID: boolean; noDCGM: boolean } {
  const counts = reasonCounts(advisory)
  const podUID = (counts.no_pod_uid ?? 0) > 0
  const noDCGM = (counts.no_dcgm_series ?? 0) > 0 && hasAnyDCGMTelemetry(advisory, counts)
  return { podUID, noDCGM }
}

/**
 * What the Efficiency group under Needs attention shows: hidden unless there
 * are firing compute-quiet workloads (current or retained last-known) or an
 * actionable DCGM misconfiguration (missing pod_uid or partial DCGM coverage).
 */
export type EfficiencyLane = 'hidden' | 'lastKnown' | 'shown'

/**
 * While Prometheus is unreachable or counted judgments are retained from a
 * Node whose latest refresh failed, the server keeps each GPU's last decision
 * until it expires, so the counts it still returns are last known, not current.
 */
export function advisoryLastKnownNote(advisory: GPUAdvisoriesResponse, now = Date.now()): string | undefined {
  if (advisory.coverage.judged <= 0) return undefined
  const at = advisory.coverage.oldestEvaluatedAt
  const age = at != null ? `, ${formatUpdatedAgo(now - at * 1000)}` : ''
  if (advisory.status === 'prometheus_unavailable') {
    return `Last known${age} · Prometheus unreachable`
  }
  const retained = advisory.coverage.retainedJudged ?? 0
  if (retained > 0) {
    return `Last known${age} · refresh failing`
  }
  return undefined
}

export function efficiencyLane(advisory: GPUAdvisoriesResponse | undefined): EfficiencyLane {
  if (!advisory) return 'hidden'
  if (advisory.status === 'pod_cache_scoped') return 'hidden'
  const hasFindings = advisory.computeQuietGpus > 0 || advisory.rows.some((r) => r.computeQuietGpus > 0)
  if (hasFindings && advisoryLastKnownNote(advisory)) return 'lastKnown'
  if (advisory.status === 'prometheus_unavailable') return 'hidden'
  const hints = advisorySetupHints(advisory)
  return hasFindings || hints.podUID || hints.noDCGM ? 'shown' : 'hidden'
}

export function formatClassSplit(split: GPUAdvisoryClassSplit): string {
  const p = split.lowerBound ? '≥' : ''
  const notJudged = split.notJudged > 0 ? ` · ${p}${split.notJudged.toLocaleString()} not judged` : ''
  return `${p}${split.requested.toLocaleString()} requested: ${p}${split.active.toLocaleString()} active · ${p}${split.computeQuiet.toLocaleString()} compute-quiet${notJudged}`
}

/** The not-judged reasons as one short clause, e.g. "3 under 24h of readings, 1 inference server". */
export function formatNotJudgedReasons(byReason: Record<string, number>): string {
  return notJudgedReasons(byReason).map((r) => `${r.count.toLocaleString()} ${r.label}`).join(', ')
}

export function formatComputeQuietCount(count: number, lowerBound: boolean): string {
  return `${lowerBound ? '≥' : ''}${count.toLocaleString()} ${count === 1 ? 'GPU' : 'GPUs'}`
}

/**
 * Where a row's link goes: the workload's Metrics tab, where its advisory is
 * shown, or the first firing Pod's when the workload has none (GPU activity
 * there covers built-in kinds only).
 */
export function advisoryRowPath(row: GPUAdvisoryRow): string {
  const { kind, group, namespace, name } = row.workload
  const workloadPath = relatedResourcePath({ kind, group, namespace: namespace ?? '', name, tab: 'metrics' })
  if (BUILTIN_WORKLOAD_GROUPS[kind] === (group ?? '') && workloadPath.startsWith('/workload/')) return workloadPath
  const pod = (row.gpus.find((g) => g.fire) ?? row.gpus[0])?.pod
  if (!pod) return workloadPath
  return relatedResourcePath({ kind: 'Pod', namespace: pod.namespace, name: pod.name, tab: 'metrics' })
}
