import { AreaChart, SeriesLegend, describePodCoverage, formatMetricValue } from '@skyhook-io/k8s-ui/components/charts'
import { isClusterScopeWithheld, type ClusterScope } from '@skyhook-io/k8s-ui/types/cluster-scope'
import type { GPUTelemetryResponse } from '@skyhook-io/k8s-ui/types/gpu-telemetry'
import { nodeHasDcgmGpuSignals, workloadRequestsDcgmGpu } from '@skyhook-io/k8s-ui/utils/extended-resources'
import { useGPUHistoryTelemetry } from '../../api/gpus'
import type { PrometheusTimeRange } from '../../api/client'
import { gpuHistoryChart, type GPUHistoryChart, type GPUHistoryMetric } from './gpuHistorySeries'

export interface GPUHistoryPanel {
  metric: GPUHistoryMetric
  label: string
  color: string
  fillColor: string
  chart?: GPUHistoryChart
}

const PANELS: Omit<GPUHistoryPanel, 'chart'>[] = [
  { metric: 'compute', label: 'GPU compute', color: '#2dd4bf', fillColor: '#2dd4bf22' },
  { metric: 'memory', label: 'GPU memory', color: '#f472b6', fillColor: '#f472b622' },
]

const UNREAD_STATES = new Set(['prometheus_unavailable', 'access_denied'])

/** GPU charts over time for a GPU Node or a workload that requests GPUs; no panels, and no request, for anything else. */
export function useGPUHistory({ kind, namespace, name, resource, range, enabled, previousPods = false, explainUnread = false }: {
  kind: string
  namespace: string
  name: string
  resource: any
  range: PrometheusTimeRange
  enabled: boolean
  previousPods?: boolean
  /** No GPU activity strip on this screen says why there are no readings, so the panels do. */
  explainUnread?: boolean
}): {
  data?: GPUTelemetryResponse
  scopeWithheld?: ClusterScope
  loading: boolean
  error: Error | null
  panels: GPUHistoryPanel[]
} {
  const hasGpu = kind === 'Node' ? nodeHasDcgmGpuSignals(resource) : workloadRequestsDcgmGpu(resource)
  const query = useGPUHistoryTelemetry({ kind, namespace, name, range, previousPods }, enabled && hasGpu)
  if (!hasGpu || !query.supported) return { panels: [], loading: false, error: null }
  const panels = PANELS.map((panel) => ({ ...panel, chart: gpuHistoryChart(query.data, panel.metric) }))
  // A retry clears the error of a read that never succeeded.
  const retrying = (query.isLoading || query.isPlaceholderData) && query.errorUpdateCount > 0
  const unread = explainUnread && UNREAD_STATES.has(query.data?.status ?? '')
  // Checked over the whole range, so the strip's current reading can be fine when this is not.
  const scopeWithheld = !query.error && isClusterScopeWithheld(query.data?.clusterScope) ? query.data.clusterScope : undefined
  return {
    data: query.data,
    scopeWithheld,
    // The placeholder is the previous range's answer: it only says which charts to expect.
    loading: query.isPlaceholderData || retrying,
    error: query.isPlaceholderData ? null : query.error ?? (unread ? new Error(query.data?.reason) : null),
    panels: retrying || unread || scopeWithheld || query.error ? panels : panels.filter((panel) => panel.chart),
  }
}

export function GPUHistoryLatest({ chart }: { chart?: GPUHistoryChart }) {
  if (chart?.latest.length !== 1 || chart.latest[0] == null) return null
  return <span className="text-sm font-semibold tabular-nums text-theme-text-primary">{formatMetricValue(chart.latest[0], chart.unit)}</span>
}

export function GPUHistoryPlot({ panel, chart, data, layout, coverage }: {
  panel: GPUHistoryPanel
  chart: GPUHistoryChart
  data: GPUTelemetryResponse
  layout: 'dashboard' | 'full'
  /** Name the Pods covered even when the list was not cut. */
  coverage?: boolean
}) {
  const capped = data.history?.mode !== 'workload-history' && (data.podsTotal ?? 0) > (data.pods ?? 0)
  const notes = [...chart.notes]
  const pods = coverage || capped ? describePodCoverage({ unit: chart.unit, pods: data.pods, podsTotal: data.podsTotal }) : undefined
  if (pods) notes.push(pods)
  return (
    <div className="space-y-1.5">
      <AreaChart
        series={chart.series}
        seriesLabels={chart.labels}
        color={panel.color}
        fillColor={panel.fillColor}
        unit={chart.unit}
        domain={data.start && data.end ? { start: data.start, end: data.end } : undefined}
        stepSeconds={data.stepSeconds}
        layout={layout}
      />
      {chart.series.length > 1 ? (
        <SeriesLegend
          series={chart.series}
          color={panel.color}
          seriesLabels={chart.labels}
          values={chart.latest.map((value) => (value == null ? undefined : formatMetricValue(value, chart.unit)))}
        />
      ) : <p className="px-1 text-xs text-theme-text-tertiary">{chart.labels[0]}</p>}
      {notes.map((note) => <p key={note} className="text-xs text-theme-text-tertiary">{note}</p>)}
    </div>
  )
}
