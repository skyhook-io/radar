import type { ReactNode } from 'react'
import { AreaChart, formatMetricValue } from '../charts'
import type { TimeSeries } from '../charts/types'
import { Badge } from '../ui/Badge'
import { Tooltip } from '../ui/Tooltip'
import { ClusterScopeNote } from '../ui/ClusterScopeNote'
import { isClusterScopeWithheld } from '../../types/cluster-scope'
import type { ServingEngine, ServingMetricPanel, ServingMetricsResponse } from '../../types/serving-metrics'

export interface ServingMetricsInput {
  data?: ServingMetricsResponse
  error?: string
  refreshNotice?: ReactNode
  /**
   * Whether pre-detection diagnostic states (`error` and `scope_unprovable`)
   * should be shown. Keep false for ordinary CPU workloads so non-serving
   * deployments stay silent when Prometheus errors or lacks cluster scope.
   */
  showDiagnosticStates?: boolean
}

export interface LatestSample {
  timestamp: number
  value: number
}

const ENGINE_LABELS: Record<Exclude<ServingEngine, 'none'>, string> = {
  vllm: 'vLLM',
  sglang: 'SGLang',
}

/** Returns the latest finite sample (timestamp + value) in a TimeSeries, or null. */
export function latestSeriesSample(series: TimeSeries | undefined): LatestSample | null {
  if (!series || !series.dataPoints.length) return null
  for (let i = series.dataPoints.length - 1; i >= 0; i--) {
    const dp = series.dataPoints[i]
    if (dp && typeof dp.value === 'number' && Number.isFinite(dp.value)) {
      return { timestamp: dp.timestamp, value: dp.value }
    }
  }
  return null
}

function isSampleRecent(sample: LatestSample | null, endUnix?: number, stepSeconds?: number): boolean {
  if (!sample) return false
  if (typeof endUnix !== 'number' || endUnix <= 0) return true
  const maxAge = Math.max((stepSeconds ?? 60) * 3, 300)
  return endUnix - sample.timestamp <= maxAge
}

function formatStaleAge(ageSeconds: number): string {
  const s = Math.max(0, Math.floor(ageSeconds))
  if (s < 60) return `${s}s ago`
  if (s < 3600) return `${Math.floor(s / 60)}m ago`
  if (s < 86400) return `${Math.floor(s / 3600)}h ago`
  return `${Math.floor(s / 86400)}d ago`
}

function findLabeledSeries(panel: ServingMetricPanel | undefined, key: string, value: string): TimeSeries | undefined {
  return panel?.series?.find((s) => s.labels?.[key] === value)
}

function PanelCard({
  title,
  headline,
  staleLabel,
  panel,
  color,
  fillColor,
  domain,
  stepSeconds,
  seriesLabels,
}: {
  title: string
  headline: ReactNode
  staleLabel?: string
  panel?: ServingMetricPanel
  color: string
  fillColor: string
  domain?: { start: number; end: number }
  stepSeconds?: number
  seriesLabels?: string[]
}) {
  const hasSeries = panel?.state === 'available' && (panel.series?.length ?? 0) > 0
  return (
    <div className="flex min-w-0 flex-col rounded-lg border border-theme-border bg-theme-surface p-3">
      <div className="flex items-start justify-between gap-2">
        <div className="min-w-0">
          <div className="flex items-center gap-1.5">
            <span className="truncate text-xs font-medium text-theme-text-secondary">{title}</span>
            {panel?.incomplete && (
              <Tooltip content="One of this panel's Prometheus sub-queries failed; showing the available series only.">
                <Badge severity="warning" size="sm">Incomplete</Badge>
              </Tooltip>
            )}
          </div>
          {panel?.metrics && panel.metrics.length > 0 && (
            <div className="truncate font-mono text-[10px] text-theme-text-tertiary">
              {panel.metrics.join(', ')}
            </div>
          )}
        </div>
        <div className="shrink-0 text-right">
          <div className="font-mono text-sm font-semibold text-theme-text-primary">{headline}</div>
          {staleLabel && (
            <div className="text-[10px] text-theme-text-tertiary">{staleLabel}</div>
          )}
        </div>
      </div>

      {seriesLabels && seriesLabels.length > 1 && hasSeries && (
        <div className="mt-1 flex flex-wrap items-center gap-2 text-[10px] text-theme-text-tertiary">
          {seriesLabels.map((lbl) => (
            <span key={lbl} className="font-mono">{lbl}</span>
          ))}
        </div>
      )}

      <div className="mt-2 min-h-[140px]">
        {hasSeries && panel ? (
          <AreaChart
            series={panel.series}
            color={color}
            fillColor={fillColor}
            unit={panel.unit}
            domain={domain}
            stepSeconds={stepSeconds}
            seriesLabels={seriesLabels}
            layout="dashboard"
            height={140}
          />
        ) : (
          <div className="flex h-[140px] items-center justify-center rounded border border-dashed border-theme-border-subtle px-3 text-center text-xs text-theme-text-tertiary">
            {panel?.state === 'no_traffic'
              ? 'Observed zero requests in this window'
              : panel?.reason || 'No samples observed in this window'}
          </div>
        )}
      </div>
    </div>
  )
}

export function ServingMetricsPanel({ input }: { input: ServingMetricsInput }) {
  const { data, error, refreshNotice, showDiagnosticStates = false } = input

  if (!data) {
    if (!error || !showDiagnosticStates) return null
    return (
      <section aria-label="LLM serving metrics" className="mb-4 space-y-2">
        <h3 className="text-[11px] font-semibold uppercase tracking-wider text-theme-text-tertiary">
          Serving metrics
        </h3>
        <div role="note" className="rounded-lg border border-theme-border bg-theme-surface px-3 py-2 text-xs text-theme-text-secondary">
          <p className="font-medium text-theme-text-primary">Serving metrics unavailable</p>
          <p className="mt-0.5 break-words">{error}</p>
        </div>
      </section>
    )
  }

  if (data.status === 'scope_unprovable') {
    if (!showDiagnosticStates) return null
    return (
      <section aria-label="LLM serving metrics" className="mb-4 space-y-2">
        <h3 className="text-[11px] font-semibold uppercase tracking-wider text-theme-text-tertiary">
          Serving metrics
        </h3>
        {isClusterScopeWithheld(data.clusterScope) ? (
          <ClusterScopeNote scope={data.clusterScope} title="Serving metrics withheld for this cluster" />
        ) : (
          <div role="note" className="rounded-lg border border-theme-border bg-theme-surface px-3 py-2 text-xs text-theme-text-secondary">
            <p className="font-medium text-theme-text-primary">Serving metrics withheld for this cluster</p>
            {data.reason && <p className="mt-0.5 break-words">{data.reason}</p>}
          </div>
        )}
      </section>
    )
  }

  if (data.status !== 'available' || data.engine === 'none' || !data.panels) {
    return null
  }

  const cachePanel = data.panels.cacheOccupancy
  const queuePanel = data.panels.waitingQueue
  const ttftPanel = data.panels.ttft

  const cacheMaxSeries = findLabeledSeries(cachePanel, 'agg', 'max')
  const cacheAvgSeries = findLabeledSeries(cachePanel, 'agg', 'avg')
  const cacheMaxSample = cachePanel.state === 'available' ? latestSeriesSample(cacheMaxSeries) : null
  const cacheAvgSample = cachePanel.state === 'available' ? latestSeriesSample(cacheAvgSeries) : null
  const queueSample = queuePanel.state === 'available' ? latestSeriesSample(queuePanel.series[0]) : null
  const p50Sample = ttftPanel.state === 'available' ? latestSeriesSample(findLabeledSeries(ttftPanel, 'percentile', 'p50')) : null
  const p95Sample = ttftPanel.state === 'available' ? latestSeriesSample(findLabeledSeries(ttftPanel, 'percentile', 'p95')) : null

  const domain =
    typeof data.start === 'number' && typeof data.end === 'number' && data.end > data.start
      ? { start: data.start, end: data.end }
      : undefined

  // Neutral observation only when BOTH max cache >= 90% and waiting queue > 0
  // are recent and time-aligned within 2 steps of each other.
  const alignTolerance = Math.max((data.stepSeconds ?? 60) * 2, 120)
  const highCacheWithQueue =
    cacheMaxSample !== null &&
    queueSample !== null &&
    isSampleRecent(cacheMaxSample, data.end, data.stepSeconds) &&
    isSampleRecent(queueSample, data.end, data.stepSeconds) &&
    Math.abs(cacheMaxSample.timestamp - queueSample.timestamp) <= alignTolerance &&
    cacheMaxSample.value >= 90 &&
    queueSample.value > 0

  const staleForAny = (...samples: Array<LatestSample | null>): string | undefined => {
    if (typeof data.end !== 'number') return undefined
    let oldestStaleTs: number | null = null
    for (const sample of samples) {
      if (sample && !isSampleRecent(sample, data.end, data.stepSeconds)) {
        if (oldestStaleTs === null || sample.timestamp < oldestStaleTs) {
          oldestStaleTs = sample.timestamp
        }
      }
    }
    if (oldestStaleTs === null) return undefined
    return `Last sample ${formatStaleAge(data.end - oldestStaleTs)}`
  }

  const cacheLabels = cachePanel.series.map((s) => (s.labels?.agg === 'max' ? 'Max' : s.labels?.agg === 'avg' ? 'Avg' : cachePanel.label))
  const ttftLabels = ttftPanel.series.map((s) => (s.labels?.percentile ? s.labels.percentile.toUpperCase() : 'TTFT'))
  const pods = data.pods ?? 0
  const podsTotal = data.podsTotal ?? pods

  return (
    <section aria-label="LLM serving metrics" className="mb-4 space-y-2.5">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <h3 className="text-[11px] font-semibold uppercase tracking-wider text-theme-text-tertiary">
            Serving metrics
          </h3>
          <Badge tone="accent1" size="sm">
            {ENGINE_LABELS[data.engine]}
          </Badge>
          <Tooltip content="Queries match this workload's current Pod names in this namespace (capped at 100 Pods); terminated Pods with different names are excluded.">
            <Badge tone="note" size="sm">
              {podsTotal > pods ? `Current Pod names (${pods} of ${podsTotal})` : 'Current Pod names'}
            </Badge>
          </Tooltip>
          {highCacheWithQueue && (
            <Badge severity="warning" size="sm">
              Cache occupancy high alongside queued requests
            </Badge>
          )}
        </div>
        {data.reason && (
          <span className="text-[11px] text-theme-text-tertiary">{data.reason}</span>
        )}
      </div>

      {refreshNotice}

      <div className="grid grid-cols-1 gap-3 lg:grid-cols-3">
        <PanelCard
          title={cachePanel.label}
          headline={
            cacheMaxSample !== null || cacheAvgSample !== null ? (
              <span className="inline-flex items-baseline gap-2">
                {cacheMaxSample !== null && (
                  <span>
                    <span className="text-[10px] font-normal text-theme-text-tertiary">max </span>
                    {formatMetricValue(cacheMaxSample.value, 'percent')}
                  </span>
                )}
                {cacheAvgSample !== null &&
                  (cacheMaxSample === null || Math.abs(cacheMaxSample.value - cacheAvgSample.value) >= 0.5) && (
                    <span className="text-xs font-normal text-theme-text-secondary">
                      avg {formatMetricValue(cacheAvgSample.value, 'percent')}
                    </span>
                  )}
              </span>
            ) : (
              <span className="text-xs font-normal text-theme-text-tertiary">—</span>
            )
          }
          staleLabel={staleForAny(cacheMaxSample, cacheAvgSample)}
          panel={cachePanel}
          color="#a855f7"
          fillColor="#a855f722"
          domain={domain}
          stepSeconds={data.stepSeconds}
          seriesLabels={cacheLabels}
        />

        <PanelCard
          title={queuePanel.label}
          headline={
            queueSample !== null ? (
              `${formatMetricValue(queueSample.value, 'count')} req`
            ) : (
              <span className="text-xs font-normal text-theme-text-tertiary">—</span>
            )
          }
          staleLabel={staleForAny(queueSample)}
          panel={queuePanel}
          color="#f59e0b"
          fillColor="#f59e0b22"
          domain={domain}
          stepSeconds={data.stepSeconds}
        />

        <PanelCard
          title={ttftPanel.label}
          headline={
            p95Sample !== null || p50Sample !== null ? (
              <span className="inline-flex items-baseline gap-2">
                {p50Sample !== null && (
                  <span className="text-xs font-normal text-theme-text-secondary">
                    p50 <span className="font-semibold text-theme-text-primary">{formatMetricValue(p50Sample.value, 'seconds')}</span>
                  </span>
                )}
                {p95Sample !== null && (
                  <span className="text-xs font-normal text-theme-text-secondary">
                    p95 <span className="font-semibold text-theme-text-primary">{formatMetricValue(p95Sample.value, 'seconds')}</span>
                  </span>
                )}
              </span>
            ) : (
              <span className="text-xs font-normal text-theme-text-tertiary">
                {ttftPanel.state === 'no_traffic' ? 'No traffic' : '—'}
              </span>
            )
          }
          staleLabel={staleForAny(p50Sample, p95Sample)}
          panel={ttftPanel}
          color="#38bdf8"
          fillColor="#38bdf822"
          domain={domain}
          stepSeconds={data.stepSeconds}
          seriesLabels={ttftLabels}
        />
      </div>
    </section>
  )
}
