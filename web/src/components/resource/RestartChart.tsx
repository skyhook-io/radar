import { hasPrometheusCharts } from '../../api/prometheusCharts'
import { useEffect, useMemo, useState } from 'react'
import { AlertCircle } from 'lucide-react'
import {
  usePrometheusResourceMetrics,
  usePrometheusStatus,
  type PrometheusResourceMetrics,
  type PrometheusSeries,
  type PrometheusTimeRange,
} from '../../api/client'
import { PARTIAL_DATA_NOTE, type ChartAnnotation } from '@skyhook-io/k8s-ui/components/charts'
import { ClusterScopeNote } from '@skyhook-io/k8s-ui/components/ui/ClusterScopeNote'
import { isClusterScopeWithheld } from '@skyhook-io/k8s-ui/types/cluster-scope'
import { Tooltip } from '../ui/Tooltip'

export interface RestartMetricsQueryState {
  data?: PrometheusResourceMetrics
  isLoading?: boolean
  error?: unknown
}

/**
 * RestartEventLane — shows observed container restarts across the active time
 * window on a dedicated strip. Sparse restarts render as discrete pins; dense
 * or crowded restart activity switches automatically to a proportional amber
 * density bar strip so onset, bursts, and healthy gaps stay legible without a
 * wall of overlapping pins.
 */
export function RestartEventLane({ kind, namespace, name, range = '1h', metricsQuery }: {
  kind: string
  namespace: string
  name: string
  range?: PrometheusTimeRange
  /** Optional pre-fetched query state so a parent grid can share one fetch
   *  between this lane and sparse chart overlays. */
  metricsQuery?: RestartMetricsQueryState
}) {
  const { data: status } = usePrometheusStatus()
  const isConnected = hasPrometheusCharts(status)
  const ownQuery = usePrometheusResourceMetrics(
    kind,
    namespace,
    name,
    'restarts',
    range,
    isConnected && !metricsQuery,
  )
  const { data: metrics, isLoading, error } = metricsQuery ?? ownQuery

  const buckets = useMemo(() => collectRestartBuckets(metrics?.result?.series), [metrics])
  const showContainerLabel = useMemo(() => hasMultipleContainers(metrics?.result?.series), [metrics])

  // Callback ref so ResizeObserver re-attaches cleanly across disconnect/reconnect
  // or loading transitions even when buckets.length is unchanged.
  const [laneEl, setLaneEl] = useState<HTMLDivElement | null>(null)
  const [laneWidth, setLaneWidth] = useState(0)
  useEffect(() => {
    if (!laneEl || typeof ResizeObserver === 'undefined') return
    const update = () => setLaneWidth(laneEl.getBoundingClientRect().width)
    update()
    const observer = new ResizeObserver(update)
    observer.observe(laneEl)
    return () => observer.disconnect()
  }, [laneEl])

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
  // back to client clock when window bounds are omitted — so a cluster of
  // restarts at the start of the window doesn't visually spread across the lane.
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
  const restartingPodCount = countDistinctRestartingPods(buckets)
  const lastTimestamp = buckets[buckets.length - 1].timestamp
  const lastSeenLabel = formatLastSeen(lastTimestamp, windowEnd)
  const densityMode = shouldUseDensityStrip(buckets, laneWidth, span)
  const densityBars = densityMode
    ? layoutDensityBars(buckets, windowStart, span, stepSeconds, laneWidth)
    : []

  return (
    <div
      className="rounded-md border border-amber-500/20 bg-amber-500/[0.04] px-3 py-2"
      data-restart-mode={densityMode ? 'density' : 'pins'}
    >
      <div className="flex items-center gap-2 mb-1.5 flex-wrap">
        <AlertCircle className="w-3.5 h-3.5 text-amber-500/70" />
        <span className="text-xs font-medium text-theme-text-secondary">
          Restarts in last {range}
        </span>
        <span className="text-xs text-theme-text-tertiary tabular-nums">
          {partial || cappedPods ? 'at least ' : ''}{totalRestarts} total
        </span>
        {isWorkload && typeof metrics?.pods === 'number' && (
          <span className="text-[11px] text-theme-text-tertiary tabular-nums">
            · {formatWorkloadPodScope(restartingPodCount, metrics.pods, partial, cappedPods ? metrics.podsTotal : undefined)}
          </span>
        )}
        {lastSeenLabel && (
          <Tooltip content={`Last observed restart: ${new Date(lastTimestamp * 1000).toLocaleString()}`}>
            <span className="text-[11px] text-theme-text-tertiary tabular-nums">
              · Last seen {lastSeenLabel}
            </span>
          </Tooltip>
        )}
      </div>

      {densityMode ? (
        <div ref={setLaneEl} className="relative h-6 overflow-hidden">
          {/* Baseline */}
          <div className="absolute inset-x-0 bottom-0 h-px bg-theme-border/40" />
          {/* Proportional density bars */}
          {densityBars.map((bar) => (
            <Tooltip
              key={bar.key}
              content={formatBucketTooltip(bar.bucket, windowStart, stepSeconds, isWorkload, showContainerLabel)}
              wrapperClassName="absolute bottom-0 h-full flex items-end group"
              wrapperStyle={{ left: bar.left, width: bar.width }}
            >
              {/* Semantic amber restart status accent matching the existing restart lane palette */}
              <div
                className="w-full rounded-t-[1.5px] bg-amber-500/70 group-hover:bg-amber-500 transition-colors"
                style={{ height: `${bar.heightPct}%` }}
              />
            </Tooltip>
          ))}
        </div>
      ) : (
        <div ref={setLaneEl} className="relative h-5">
          {/* Baseline */}
          <div className="absolute inset-x-0 top-1/2 h-px bg-theme-border/40" />
          {/* Discrete lollipop pins */}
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
      )}

      {partial && (
        <p className="mt-1.5 text-xs text-theme-text-tertiary">{PARTIAL_DATA_NOTE}</p>
      )}
    </div>
  )
}

// ============================================================================
// Internals & helpers shared with Pod chart overlays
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
  /** True when any contributing container delta came from a synthetic 1s
   *  young-pod baseline anchor (so exact restart timing is unknown). */
  hasSyntheticBaseline?: boolean
  total: number
  entries: RestartBucketEntry[]
}

const MAX_TOOLTIP_ENTRIES = 5
export const DENSITY_BUCKET_THRESHOLD = 20
const MIN_PIN_SPACING_PX = 14
const MIN_PIN_COLLISION_PX = 8
const MIN_BAR_WIDTH_PX = 3
const MAX_BAR_WIDTH_PX = 12
const BAR_GAP_PX = 1
export const SPARSE_OVERLAY_MAX_BUCKETS = 8
export const SPARSE_OVERLAY_MAX_STEP_SECONDS = 120

export interface DensityBarItem {
  key: string
  bucket: RestartBucket
  left: string
  width: string
  heightPct: number
}

/**
 * Switch from discrete pins to a compact density bar strip when there are too
 * many active buckets, when any two pins would collide (< 8px), or when a
 * majority of pins crowd below ~14px in a narrow lane.
 */
export function shouldUseDensityStrip(
  buckets: readonly RestartBucket[],
  laneWidthPx: number,
  spanSeconds: number,
): boolean {
  if (buckets.length > DENSITY_BUCKET_THRESHOLD) return true
  if (laneWidthPx <= 0 || spanSeconds <= 0 || buckets.length < 2) return false
  let minGapPx = Infinity
  let crowdedPairs = 0
  for (let i = 1; i < buckets.length; i++) {
    const gapPx = ((buckets[i].timestamp - buckets[i - 1].timestamp) / spanSeconds) * laneWidthPx
    if (gapPx < minGapPx) minGapPx = gapPx
    if (gapPx < MIN_PIN_SPACING_PX) crowdedPairs++
  }
  if (minGapPx < MIN_PIN_COLLISION_PX) return true
  return buckets.length >= 7 && crowdedPairs >= Math.ceil(buckets.length / 2) && minGapPx < MIN_PIN_SPACING_PX
}

/**
 * Computes non-overlapping, right-edge-clamped density bars. When `laneWidthPx`
 * is measured, bars are laid out in CSS pixels and adjacent buckets that would
 * overlap in screen space coalesce into one combined bar so every bar remains
 * hoverable with an honest merged interval and count.
 */
export function layoutDensityBars(
  buckets: readonly RestartBucket[],
  windowStart: number,
  spanSeconds: number,
  stepSeconds: number | undefined,
  laneWidthPx: number,
): DensityBarItem[] {
  if (buckets.length === 0 || spanSeconds <= 0) return []

  if (laneWidthPx > 0) {
    const rawStepPx = stepSeconds ? (stepSeconds / spanSeconds) * laneWidthPx : laneWidthPx * 0.012
    const barWidthPx = Math.min(
      laneWidthPx,
      Math.max(MIN_BAR_WIDTH_PX, Math.min(MAX_BAR_WIDTH_PX, Math.floor(rawStepPx))),
    )
    const coalesced: { leftPx: number; bucket: RestartBucket }[] = []

    for (const bucket of buckets) {
      const centerPx = Math.max(0, Math.min(laneWidthPx, ((bucket.timestamp - windowStart) / spanSeconds) * laneWidthPx))
      const leftPx = Math.max(0, Math.min(laneWidthPx - barWidthPx, Math.round(centerPx - barWidthPx / 2)))
      const prev = coalesced[coalesced.length - 1]
      if (prev && leftPx < prev.leftPx + barWidthPx + BAR_GAP_PX) {
        prev.bucket = mergeRestartBuckets(prev.bucket, bucket)
      } else {
        coalesced.push({ leftPx, bucket })
      }
    }

    const maxTotal = coalesced.reduce((m, item) => Math.max(m, item.bucket.total), 1)
    return coalesced.map((item) => ({
      key: `${item.bucket.fromTimestamp}-${item.bucket.timestamp}`,
      bucket: item.bucket,
      left: `${item.leftPx}px`,
      width: `${barWidthPx}px`,
      heightPct: maxTotal <= 1 ? 65 : Math.round(35 + (item.bucket.total / maxTotal) * 65),
    }))
  }

  // SSR / pre-measurement fallback: stay strictly within [0, 100%] without minWidth overflow.
  const barWidthPct = stepSeconds ? Math.max(0.6, Math.min(4, (stepSeconds / spanSeconds) * 100)) : 1.2
  const maxTotal = buckets.reduce((m, b) => Math.max(m, b.total), 1)
  return buckets.map((bucket) => {
    const barEndPct = Math.max(0, Math.min(100, ((bucket.timestamp - windowStart) / spanSeconds) * 100))
    const leftPct = Math.max(0, Math.min(100 - barWidthPct, barEndPct - barWidthPct / 2))
    return {
      key: `${bucket.fromTimestamp}-${bucket.timestamp}`,
      bucket,
      left: `${leftPct}%`,
      width: `${barWidthPct}%`,
      heightPct: maxTotal <= 1 ? 65 : Math.round(35 + (bucket.total / maxTotal) * 65),
    }
  })
}

function mergeRestartBuckets(a: RestartBucket, b: RestartBucket): RestartBucket {
  const byKey = new Map<string, RestartBucketEntry>()
  for (const entry of [...a.entries, ...b.entries]) {
    const key = entry.container ? `${entry.pod}\0${entry.container}` : entry.pod
    const existing = byKey.get(key)
    if (existing) {
      existing.count += entry.count
    } else {
      byKey.set(key, { ...entry })
    }
  }
  const entries = Array.from(byKey.values()).sort(
    (x, y) =>
      y.count - x.count ||
      x.pod.localeCompare(y.pod) ||
      (x.container ?? '').localeCompare(y.container ?? ''),
  )
  return {
    timestamp: Math.max(a.timestamp, b.timestamp),
    fromTimestamp: Math.min(a.fromTimestamp, b.fromTimestamp),
    ...(a.hasSyntheticBaseline || b.hasSyntheticBaseline ? { hasSyntheticBaseline: true } : {}),
    total: entries.reduce((sum, e) => sum + e.count, 0),
    entries,
  }
}

/**
 * Produces lightweight restart overlay annotations for single-Pod CPU/Memory
 * charts only when restarts are sparse and observation granularity is fine
 * enough (<= 2m step and <= 2m actual per-bucket interval) for visual waveform
 * correlation. Buckets spanning multi-step scrape gaps are omitted so we never
 * pin a stale restart onto the end of a gap.
 */
export function buildSparseRestartAnnotations(
  metrics: PrometheusResourceMetrics | undefined,
): ChartAnnotation[] {
  if (!metrics || isClusterScopeWithheld(metrics.clusterScope)) return []
  const stepSeconds = metrics.stepSeconds
  if (typeof stepSeconds !== 'number' || stepSeconds <= 0 || stepSeconds > SPARSE_OVERLAY_MAX_STEP_SECONDS) {
    return []
  }
  const buckets = collectRestartBuckets(metrics.result?.series)
  if (buckets.length === 0 || buckets.length > SPARSE_OVERLAY_MAX_BUCKETS) return []
  const preciseBuckets = buckets.filter((b) => {
    if (b.hasSyntheticBaseline) return false
    const observedSpan = b.timestamp - b.fromTimestamp
    // Exclude multi-step scrape gaps (> 2m) and synthetic young-pod baseline
    // anchors whose real restart could have occurred anytime before first scrape.
    return observedSpan > 1 && observedSpan <= SPARSE_OVERLAY_MAX_STEP_SECONDS
  })
  if (preciseBuckets.length === 0) return []
  const multiContainer = hasMultipleContainers(metrics.result?.series)
  const windowStart = typeof metrics.start === 'number' ? metrics.start : preciseBuckets[0].fromTimestamp

  return preciseBuckets.map((bucket) => {
    const timeRange = formatCompactInterval(bucket, windowStart, stepSeconds)
    const countPart = bucket.total > 1 ? `×${bucket.total}` : '×1'
    let detail: string | undefined
    if (multiContainer) {
      const names = bucket.entries
        .slice(0, 2)
        .map((e) => (e.container ? `${e.container}${e.count > 1 && bucket.entries.length > 1 ? ` ×${e.count}` : ''}` : `${e.count}`))
      detail = bucket.entries.length > 2 ? `${names.join(', ')} +${bucket.entries.length - 2}` : names.join(', ')
    }
    return {
      timestamp: bucket.timestamp,
      label: `${countPart} · ${timeRange}`,
      ...(detail ? { detail } : {}),
      kind: 'restart',
    }
  })
}

export function collectRestartBuckets(series: PrometheusSeries[] | undefined): RestartBucket[] {
  if (!series) return []
  const byTimestamp = new Map<number, { fromTimestamp: number; hasSyntheticBaseline: boolean; entries: Map<string, RestartBucketEntry> }>()

  for (const s of series) {
    const pod = s.labels.pod ?? 'pod'
    const container = s.labels.container || undefined
    const entryKey = container ? `${pod}\0${container}` : pod

    // The backend returns a monotonic cumulative-in-window counter per
    // container; positive deltas between consecutive finite samples give each
    // bucket's observed restart count and observation interval.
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
          const isSyntheticAnchor = dp.timestamp - prevTimestamp <= 1
          let slot = byTimestamp.get(dp.timestamp)
          if (!slot) {
            slot = {
              fromTimestamp: prevTimestamp,
              hasSyntheticBaseline: isSyntheticAnchor,
              entries: new Map<string, RestartBucketEntry>(),
            }
            byTimestamp.set(dp.timestamp, slot)
          } else {
            if (prevTimestamp < slot.fromTimestamp) {
              slot.fromTimestamp = prevTimestamp
            }
            if (isSyntheticAnchor) {
              slot.hasSyntheticBaseline = true
            }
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
    buckets.push({
      timestamp,
      fromTimestamp: slot.fromTimestamp,
      ...(slot.hasSyntheticBaseline ? { hasSyntheticBaseline: true } : {}),
      total,
      entries,
    })
  }
  buckets.sort((a, b) => a.timestamp - b.timestamp)
  return buckets
}

function countDistinctRestartingPods(buckets: readonly RestartBucket[]): number {
  const pods = new Set<string>()
  for (const b of buckets) {
    for (const e of b.entries) {
      pods.add(e.pod)
    }
  }
  return pods.size
}

function formatWorkloadPodScope(
  restartingPods: number,
  queriedPods: number,
  partial: boolean,
  cappedTotal?: number,
): string {
  const prefix = partial ? 'at least ' : ''
  if (cappedTotal && cappedTotal > queriedPods) {
    return `${prefix}${restartingPods} of ${queriedPods} queried (${cappedTotal} total) current pods`
  }
  if (queriedPods <= 1) {
    return 'current pod'
  }
  return `${prefix}${restartingPods} of ${queriedPods} current pods`
}

function formatLastSeen(timestampSec: number, windowEndSec: number): string | null {
  const deltaSec = Math.max(0, Math.round(windowEndSec - timestampSec))
  if (deltaSec < 60) return '<1m ago'
  const mins = Math.round(deltaSec / 60)
  if (mins < 60) return `${mins}m ago`
  const hours = Math.round(deltaSec / 3600)
  if (hours < 48) return `${hours}h ago`
  const days = Math.round(deltaSec / 86400)
  return `${days}d ago`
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
    ? `${bucket.total} restarts (${visible.join(', ')}, +${overflow} more)`
    : visible.join(', ')
  return `${timeText} · ${summary}`
}

function formatCompactInterval(bucket: RestartBucket, windowStart: number, stepSeconds: number): string {
  const stepStart = bucket.timestamp - stepSeconds
  const observedStart = bucket.fromTimestamp < bucket.timestamp - 1 ? bucket.fromTimestamp : stepStart
  const startSec = Math.max(windowStart, Math.min(stepStart, observedStart))
  const startStr = new Date(startSec * 1000).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
  const endStr = new Date(bucket.timestamp * 1000).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
  return startStr === endStr ? endStr : `${startStr}–${endStr}`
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
