import { hasPrometheusCharts } from '../../api/prometheusCharts'
import { useEffect, useMemo } from 'react'
import { AlertCircle } from 'lucide-react'
import { usePrometheusResourceMetrics, usePrometheusStatus, type PrometheusSeries, type PrometheusTimeRange } from '../../api/client'
import { PARTIAL_DATA_NOTE } from '@skyhook-io/k8s-ui/components/charts'
import { ClusterScopeNote } from '@skyhook-io/k8s-ui/components/ui/ClusterScopeNote'
import { isClusterScopeWithheld } from '@skyhook-io/k8s-ui/types/cluster-scope'
import { Tooltip } from '../ui/Tooltip'

/**
 * RestartEventLane — vertical markers at each observed restart bucket, on a
 * dedicated row below the chart. Markers stay readable when they cluster
 * because they don't overlay the chart waveform. Uses KSM or native GKE
 * restart counters — silently hidden when Prom isn't connected or the series
 * doesn't exist, but says why when the metrics store couldn't be kept to this
 * cluster, and notes an answer the store gave only in part.
 */
export function RestartEventLane({ kind, namespace, name, range = '1h' }: {
  kind: string
  namespace: string
  name: string
  range?: PrometheusTimeRange
}) {
  const { data: status } = usePrometheusStatus()
  const isConnected = hasPrometheusCharts(status)
  const { data: metrics, isLoading, error } = usePrometheusResourceMetrics(kind, namespace, name, 'restarts', range, isConnected)

  const buckets = useMemo(() => collectRestartBuckets(metrics?.result?.series), [metrics])
  const showContainerLabel = useMemo(() => hasMultipleContainers(metrics?.result?.series), [metrics])

  // A real Prom-side failure shouldn't look identical to "no restarts" — log
  // it so an operator investigating a missing lane has a breadcrumb. The lane
  // still hides because we don't want a permanent red banner on every pod.
  // Effect-gated so we log once per error change, not on every re-render.
  useEffect(() => {
    if (error) {
      console.warn('[RestartEventLane] restart query failed', error)
    }
  }, [error])

  if (!isConnected || isLoading) return null
  // A withheld answer has no series; hiding the lane would read as "no restarts".
  if (isClusterScopeWithheld(metrics?.clusterScope)) {
    return <ClusterScopeNote scope={metrics?.clusterScope} title="Restart history withheld for this cluster" />
  }
  const partial = metrics?.partial === true
  const isWorkload = kind.toLowerCase() !== 'pod'
  const cappedPods =
    isWorkload &&
    typeof metrics?.pods === 'number' &&
    typeof metrics?.podsTotal === 'number' &&
    metrics.podsTotal > metrics.pods

  // A partial or pod-capped answer may be missing restarts: an empty one is
  // not "no restarts", and its count is only a lower bound.
  if (buckets.length === 0) {
    if (!partial && !cappedPods) return null
    return (
      <div className="rounded-md border border-theme-border bg-theme-surface/30 px-3 py-2">
        <div className="flex items-center gap-2 mb-1">
          <AlertCircle className="w-3.5 h-3.5 text-theme-text-tertiary" />
          <span className="text-xs font-medium text-theme-text-secondary">
            {partial
              ? 'No restarts seen in a partial answer'
              : `No restarts seen in ${metrics?.pods} of ${metrics?.podsTotal} current pods`}
          </span>
        </div>
        {partial && (
          <p className="text-xs text-theme-text-tertiary">{PARTIAL_DATA_NOTE}</p>
        )}
      </div>
    )
  }

  // Position markers within the server's query window when available — falling
  // back to client clock for older Radar agents — so a cluster of restarts at
  // the start of the window doesn't visually spread across the whole lane.
  const hasServerWindow =
    typeof metrics?.start === 'number' &&
    typeof metrics?.end === 'number' &&
    metrics.end > metrics.start
  const windowEnd = hasServerWindow ? metrics.end! : Date.now() / 1000
  const windowStart = hasServerWindow ? metrics.start! : windowEnd - rangeToSeconds(range)
  const span = windowEnd - windowStart
  const stepSeconds = typeof metrics?.stepSeconds === 'number' && metrics.stepSeconds > 0
    ? metrics.stepSeconds
    : undefined

  const totalRestarts = buckets.reduce((n, b) => n + b.total, 0)

  return (
    <div className="rounded-md border border-amber-500/20 bg-amber-500/[0.04] px-3 py-2">
      <div className="flex items-center gap-2 mb-1.5 flex-wrap">
        <AlertCircle className="w-3.5 h-3.5 text-amber-500/70" />
        <span className="text-xs font-medium text-theme-text-secondary">
          Restarts in last {range}
        </span>
        <span className="text-xs text-theme-text-quaternary tabular-nums">
          {partial || cappedPods ? 'at least ' : ''}{totalRestarts} total
        </span>
        {isWorkload && typeof metrics?.pods === 'number' && (
          <span className="text-[11px] text-theme-text-quaternary tabular-nums">
            · {cappedPods ? `${metrics.pods} of ${metrics.podsTotal} current pods` : 'current pods'}
          </span>
        )}
      </div>
      <div className="relative h-5">
        {/* Baseline */}
        <div className="absolute inset-x-0 top-1/2 h-px bg-theme-border/40" />
        {/* Markers */}
        {buckets.map((bucket) => {
          const left = `${Math.max(0, Math.min(100, ((bucket.timestamp - windowStart) / span) * 100))}%`
          return (
            <Tooltip
              key={bucket.timestamp}
              content={formatBucketTooltip(bucket, windowStart, stepSeconds, isWorkload, showContainerLabel)}
              wrapperClassName="absolute top-0 h-full w-2 -translate-x-1/2 flex justify-center"
              wrapperStyle={{ left }}
            >
              <div className="relative h-full w-px bg-amber-500/80">
                <div className="absolute -top-0.5 left-1/2 -translate-x-1/2 w-1.5 h-1.5 rounded-full bg-amber-500" />
              </div>
            </Tooltip>
          )
        })}
      </div>
      {partial && (
        <p className="mt-1.5 text-xs text-theme-text-tertiary">{PARTIAL_DATA_NOTE}</p>
      )}
    </div>
  )
}

// ============================================================================
// Internals
// ============================================================================

export interface RestartBucketEntry {
  pod: string
  container?: string
  count: number
}

export interface RestartBucket {
  timestamp: number
  /** Earliest preceding observation timestamp contributing to this bucket,
   *  so tooltips widen honestly across multi-step scrape gaps. */
  fromTimestamp: number
  total: number
  entries: RestartBucketEntry[]
}

const MAX_TOOLTIP_ENTRIES = 5

export function collectRestartBuckets(series: PrometheusSeries[] | undefined): RestartBucket[] {
  if (!series) return []
  const byTimestamp = new Map<number, { fromTimestamp: number; entries: Map<string, RestartBucketEntry> }>()

  for (const s of series) {
    const pod = s.labels.pod ?? 'pod'
    const container = s.labels.container || undefined
    const entryKey = container ? `${pod}\0${container}` : pod

    // The backend returns a monotonic cumulative-in-window counter per
    // container (and older Radar agents return a rolling hourly count).
    // Positive deltas between consecutive finite samples give each bucket's
    // observed restart count.
    let prev: number | null = null
    let prevTimestamp: number | null = null
    for (const dp of s.dataPoints) {
      // Skip gap samples and drop the previous reference so explicit nulls
      // never fabricate a restart across an unknown gap.
      if (dp.value == null || !Number.isFinite(dp.value)) {
        prev = null
        prevTimestamp = null
        continue
      }
      if (prev !== null && prevTimestamp !== null) {
        const delta = Math.round(dp.value - prev)
        if (delta > 0) {
          let slot = byTimestamp.get(dp.timestamp)
          if (!slot) {
            slot = { fromTimestamp: prevTimestamp, entries: new Map<string, RestartBucketEntry>() }
            byTimestamp.set(dp.timestamp, slot)
          } else if (prevTimestamp < slot.fromTimestamp) {
            slot.fromTimestamp = prevTimestamp
          }
          const existing = slot.entries.get(entryKey)
          if (existing) {
            existing.count += delta
          } else {
            slot.entries.set(entryKey, { pod, container, count: delta })
          }
        }
      }
      prev = dp.value
      prevTimestamp = dp.timestamp
    }
  }

  const buckets: RestartBucket[] = []
  for (const [timestamp, slot] of byTimestamp) {
    const entries = Array.from(slot.entries.values()).sort(
      (a, b) =>
        b.count - a.count ||
        a.pod.localeCompare(b.pod) ||
        (a.container ?? '').localeCompare(b.container ?? ''),
    )
    const total = entries.reduce((sum, e) => sum + e.count, 0)
    buckets.push({ timestamp, fromTimestamp: slot.fromTimestamp, total, entries })
  }
  buckets.sort((a, b) => a.timestamp - b.timestamp)
  return buckets
}

function hasMultipleContainers(series: PrometheusSeries[] | undefined): boolean {
  if (!series || series.length < 2) return false
  const containersByPod = new Map<string, Set<string>>()
  for (const s of series) {
    const container = s.labels.container
    if (!container) continue
    const pod = s.labels.pod ?? 'pod'
    let set = containersByPod.get(pod)
    if (!set) {
      set = new Set<string>()
      containersByPod.set(pod, set)
    }
    set.add(container)
    if (set.size > 1) return true
  }
  return false
}

export function formatBucketTooltip(
  bucket: RestartBucket,
  windowStart: number,
  stepSeconds: number | undefined,
  isWorkload: boolean,
  showContainerLabel: boolean,
): string {
  const timeText = formatBucketTime(bucket, windowStart, stepSeconds)
  const visible = bucket.entries.slice(0, MAX_TOOLTIP_ENTRIES).map((e) => {
    const label = showContainerLabel && e.container
      ? (isWorkload ? `${e.pod}/${e.container}` : e.container)
      : e.pod
    return `${label}${e.count > 1 ? ` ×${e.count}` : ''}`
  })
  const overflow = bucket.entries.length - visible.length
  const summary = overflow > 0
    ? `${visible.join(', ')} (+${overflow} more)`
    : visible.join(', ')
  return `${timeText} · ${summary}`
}

function formatBucketTime(bucket: RestartBucket, windowStart: number, stepSeconds: number | undefined): string {
  const endDate = new Date(bucket.timestamp * 1000)
  // Widen the displayed interval across multi-step gaps (when the preceding
  // observation was earlier than timestamp - stepSeconds).
  const stepStart = stepSeconds ? bucket.timestamp - stepSeconds : bucket.fromTimestamp
  const observedStart = bucket.fromTimestamp < bucket.timestamp - 1 ? bucket.fromTimestamp : stepStart
  const bucketStartSec = Math.max(windowStart, Math.min(stepStart, observedStart))
  if ((!stepSeconds || stepSeconds < 60) && bucket.timestamp - bucketStartSec < 60) {
    return endDate.toLocaleString()
  }
  if (bucketStartSec >= bucket.timestamp) {
    return endDate.toLocaleString()
  }
  const startDate = new Date(bucketStartSec * 1000)
  const sameDay =
    startDate.getFullYear() === endDate.getFullYear() &&
    startDate.getMonth() === endDate.getMonth() &&
    startDate.getDate() === endDate.getDate()
  if (sameDay) {
    const endTime = endDate.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
    return `${startDate.toLocaleString([], { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' })}–${endTime}`
  }
  return `${startDate.toLocaleString([], { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' })}–${endDate.toLocaleString([], { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' })}`
}

function rangeToSeconds(range: PrometheusTimeRange): number {
  const match = range.match(/^(\d+)([mhd])$/)
  if (!match) return 3600 // default to 1h if unrecognized
  const n = parseInt(match[1], 10)
  switch (match[2]) {
    case 'm': return n * 60
    case 'h': return n * 3600
    case 'd': return n * 86400
    default: return 3600
  }
}
