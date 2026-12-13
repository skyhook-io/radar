import type { GPUAdvisoriesResponse, GPUAdvisoryClassSplit, GPUAdvisoryRow } from '../../api/gpus'
import { BUILTIN_WORKLOAD_GROUPS } from '@skyhook-io/k8s-ui/utils/extended-resources'
import { formatUpdatedAgo } from '@skyhook-io/k8s-ui'
import { relatedResourcePath } from '../../utils/navigation'
import { formatCostPerHour } from '../cost/format'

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
  not_evaluated: 'not read yet',
  evaluation_expired: 'reading expired',
  no_reading: 'no reading',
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
 * Every not-judged reason the caller's GPUs carry: from the class split, from
 * the response's own counts when the caller cannot list Nodes, or from
 * validation rows otherwise.
 */
function reasonCounts(advisory: GPUAdvisoriesResponse): Record<string, number> {
  const out: Record<string, number> = {}
  if (advisory.classes.length > 0) {
    for (const c of advisory.classes) {
      for (const [reason, count] of Object.entries(c.notJudgedByReason)) out[reason] = (out[reason] ?? 0) + count
    }
    return out
  }
  if (advisory.notJudgedByReason) return advisory.notJudgedByReason
  for (const row of advisory.rows) {
    for (const gpu of row.gpus) {
      if (!gpu.fire && gpu.reason) out[gpu.reason] = (out[gpu.reason] ?? 0) + 1
    }
  }
  return out
}

export function advisorySetupHints(advisory: GPUAdvisoriesResponse): { podUID: boolean; noDCGM: boolean } {
  const counts = reasonCounts(advisory)
  return { podUID: (counts.no_pod_uid ?? 0) > 0, noDCGM: (counts.no_dcgm_series ?? 0) > 0 }
}

/**
 * What the Efficiency group under Needs attention shows: nothing when the
 * caller has no GPU the advisory could judge and nothing to fix; otherwise
 * why it cannot judge (Radar watches some namespaces, no Prometheus) or its
 * findings.
 */
export type EfficiencyLane = 'hidden' | 'scoped' | 'unconnected' | 'lastKnown' | 'shown'

/**
 * With Prometheus unreachable the server keeps each GPU's last decision until
 * it expires, so the counts it still returns are last known, not current.
 */
export function advisoryLastKnownNote(advisory: GPUAdvisoriesResponse, now = Date.now()): string | undefined {
  if (advisory.status !== 'prometheus_unavailable' || advisory.coverage.judged <= 0) return undefined
  const at = advisory.coverage.oldestEvaluatedAt
  return `Last known${at != null ? `, ${formatUpdatedAgo(now - at * 1000)}` : ''} · Prometheus unreachable`
}

export function efficiencyLane(advisory: GPUAdvisoriesResponse | undefined): EfficiencyLane {
  if (!advisory) return 'hidden'
  const hints = advisorySetupHints(advisory)
  // Without Node access the server cannot count exclusive GPUs, so whether
  // there are any is unknown rather than none.
  const hasGPUs = (advisory.coverage.total ?? 0) > 0 || advisory.classSplit === 'needs_node_access'
  if (advisory.status === 'pod_cache_scoped') return hasGPUs ? 'scoped' : 'hidden'
  if (advisoryLastKnownNote(advisory)) return 'lastKnown'
  if (advisory.status === 'prometheus_unavailable') return hasGPUs ? 'unconnected' : 'hidden'
  return advisory.rows.length > 0 || hints.podUID || hints.noDCGM || hasGPUs ? 'shown' : 'hidden'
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

const IDLE_RATE_WITHHELD_LABELS: Record<string, string> = {
  not_firing: 'not compute-quiet',
  shared: 'shared GPU',
  attribution_incomplete: 'Pod not verified',
  no_price: 'no OpenCost GPU price for its node',
  no_gpu_count: 'no OpenCost GPU count for its node',
  count_mismatch: "OpenCost's GPU count differs from the node's",
  no_node_total: 'no OpenCost node price to check against',
  price_exceeds_node: 'GPU price above the node price',
  price_scope_unprovable: "prices not proven to be this cluster's",
  cost_source_unsupported: 'priced from OpenCost metrics only, not Kubecost',
  cost_unavailable: 'cost source unavailable',
  price_access_denied: 'prices need permission to list Nodes',
}

export function idleRateWithheldLabel(reason: string | undefined): string {
  if (!reason) return 'price withheld'
  return IDLE_RATE_WITHHELD_LABELS[reason] ?? reason.replace(/_/g, ' ')
}

/** Withheld reasons as one clause, e.g. "1 no OpenCost GPU price for its node"; the count is left out when every GPU shares one reason. */
export function formatWithheldReasons(byReason: Record<string, number>): string {
  const entries = Object.entries(byReason).filter(([, n]) => n > 0)
  if (entries.length === 1) return idleRateWithheldLabel(entries[0][0])
  return entries
    .sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
    .map(([reason, n]) => `${n.toLocaleString()} ${idleRateWithheldLabel(reason)}`)
    .join(', ')
}

/**
 * A row's hourly price of its compute-quiet GPUs: "$2.50/hr per GPU · $5.00/hr",
 * "2 at $2.50/hr, 1 at $3.00/hr · $8.00/hr",
 * "$2.50/hr for 1 of 2 GPUs · withheld: …" or "price withheld: …". null when
 * the row has no priced or withheld GPU (an older Radar sends neither).
 */
export function formatRowIdleCost(row: GPUAdvisoryRow): string | null {
  const firing = row.gpus.filter((g) => g.fire && g.idleGpuHourlyRate !== undefined)
  if (firing.length === 0) return null
  const rates = firing.map((g) => g.idleGpuHourlyRate).filter((v): v is number => v != null)
  const withheld: Record<string, number> = {}
  for (const g of firing) {
    if (g.idleGpuHourlyRate == null) withheld[g.idleGpuHourlyRateWithheld ?? ''] = (withheld[g.idleGpuHourlyRateWithheld ?? ''] ?? 0) + 1
  }
  const currency = firing[0].currency
  if (rates.length === 0) return `price withheld: ${formatWithheldReasons(withheld)}`
  const sum = rates.reduce((a, b) => a + b, 0)
  if (rates.length < firing.length) {
    return `${formatCostPerHour(sum, currency)} for ${rates.length} of ${firing.length} GPUs · withheld: ${formatWithheldReasons(withheld)}`
  }
  if (rates.length === 1) return formatCostPerHour(sum, currency)
  if (rates.every((r) => r === rates[0])) return `${formatCostPerHour(rates[0], currency)} per GPU · ${formatCostPerHour(sum, currency)}`
  const counts = new Map<number, number>()
  for (const r of rates) counts.set(r, (counts.get(r) ?? 0) + 1)
  const each = [...counts].sort((a, b) => a[0] - b[0]).map(([r, n]) => `${n} at ${formatCostPerHour(r, currency)}`).join(', ')
  return `${each} · ${formatCostPerHour(sum, currency)}`
}
