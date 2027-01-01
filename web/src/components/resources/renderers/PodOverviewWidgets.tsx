import { useMemo, useState } from 'react'
import { clsx } from 'clsx'
import { Activity, ArrowRight, RefreshCw, Terminal } from 'lucide-react'
import { AreaChart, type ReferenceLine, type TimeSeries } from '@skyhook-io/k8s-ui/components/charts'
import {
  formatCPUNanocores,
  formatMemoryBytes,
} from '@skyhook-io/k8s-ui/utils/format'
import { usePodLogs, type PrometheusResourceMetrics } from '../../../api/client'
import { computeRequestLimitLines } from '../../resource/PrometheusCharts'

interface PodOverviewPrometheusChartsProps {
  data: any
  cpuResponse?: PrometheusResourceMetrics
  memoryResponse?: PrometheusResourceMetrics
  cpuLoading?: boolean
  memoryLoading?: boolean
  onOpenMetrics?: () => void
}

export function getLatestSeriesSample(series: TimeSeries[]): { value: number; timestamp: number } | null {
  let total = 0
  let latestTs = 0
  let found = false
  for (const s of series) {
    for (let i = s.dataPoints.length - 1; i >= 0; i--) {
      const dp = s.dataPoints[i]
      if (dp?.value != null && Number.isFinite(dp.value)) {
        total += dp.value
        if (dp.timestamp > latestTs) latestTs = dp.timestamp
        found = true
        break
      }
    }
  }
  return found ? { value: total, timestamp: latestTs } : null
}

export function getLatestSeriesValue(series: TimeSeries[]): number | null {
  return getLatestSeriesSample(series)?.value ?? null
}

export function PodOverviewPrometheusCharts({
  data,
  cpuResponse,
  memoryResponse,
  cpuLoading,
  memoryLoading,
  onOpenMetrics,
}: PodOverviewPrometheusChartsProps) {
  const cpuSeries: TimeSeries[] = useMemo(
    () => (cpuResponse?.result?.series ?? []).filter((s) => s.dataPoints?.length > 0),
    [cpuResponse],
  )
  const memSeries: TimeSeries[] = useMemo(
    () => (memoryResponse?.result?.series ?? []).filter((s) => s.dataPoints?.length > 0),
    [memoryResponse],
  )
  const cpuRefLines = useMemo<ReferenceLine[] | undefined>(
    () => computeRequestLimitLines(data, 'Pod', 'cpu'),
    [data],
  )
  const memRefLines = useMemo<ReferenceLine[] | undefined>(
    () => computeRequestLimitLines(data, 'Pod', 'memory'),
    [data],
  )

  const hasAnySeries = cpuSeries.length > 0 || memSeries.length > 0
  const isLoading = !hasAnySeries && (cpuLoading || memoryLoading)

  if (!hasAnySeries && !isLoading) return null

  const latestCpu = getLatestSeriesValue(cpuSeries)
  const latestMem = getLatestSeriesValue(memSeries)
  const cpuDomain =
    typeof cpuResponse?.start === 'number' && typeof cpuResponse?.end === 'number' && cpuResponse.end > cpuResponse.start
      ? { start: cpuResponse.start, end: cpuResponse.end }
      : undefined
  const memDomain =
    typeof memoryResponse?.start === 'number' && typeof memoryResponse?.end === 'number' && memoryResponse.end > memoryResponse.start
      ? { start: memoryResponse.start, end: memoryResponse.end }
      : undefined

  return (
    <section className="@container/pod-charts min-w-0 rounded-xl border border-theme-border bg-theme-surface p-4 shadow-theme-sm">
      <div className="mb-3 flex items-center justify-between gap-2">
        <div className="flex items-center gap-2 min-w-0">
          <Activity className="w-4 h-4 shrink-0 text-theme-text-tertiary" />
          <h2 className="text-xs font-semibold uppercase tracking-wide text-theme-text-secondary">
            CPU & Memory
          </h2>
          <span className="text-[11px] text-theme-text-tertiary">last 1h</span>
        </div>
        {onOpenMetrics && (
          <button
            type="button"
            onClick={onOpenMetrics}
            className="inline-flex items-center gap-1 text-xs font-medium text-accent-text hover:underline shrink-0"
          >
            Full Metrics <ArrowRight className="w-3 h-3" />
          </button>
        )}
      </div>

      {isLoading ? (
        <div className="grid grid-cols-1 @[520px]/pod-charts:grid-cols-2 gap-4">
          <div className="h-[175px] rounded-lg bg-theme-elevated/40 animate-pulse" />
          <div className="h-[175px] rounded-lg bg-theme-elevated/40 animate-pulse" />
        </div>
      ) : (
        <div className="grid grid-cols-1 @[520px]/pod-charts:grid-cols-2 gap-4">
          {/* CPU Chart */}
          <div className="min-w-0 rounded-lg border border-theme-border-subtle bg-theme-base/35 p-3">
            <div className="mb-1.5 flex items-baseline justify-between gap-2">
              <span className="text-xs font-medium text-theme-text-secondary">CPU</span>
              {latestCpu !== null && (
                <span className="font-mono text-xs font-medium text-blue-600 dark:text-blue-400">
                  {formatCPUNanocores(latestCpu * 1e9)}
                </span>
              )}
            </div>
            {cpuSeries.length > 0 ? (
              <AreaChart
                series={cpuSeries}
                color="#60a5fa"
                fillColor="#60a5fa22"
                unit="cores"
                domain={cpuDomain}
                stepSeconds={cpuResponse?.stepSeconds}
                referenceLines={cpuRefLines}
                layout="dashboard"
                height={150}
              />
            ) : (
              <div className="flex h-[150px] items-center justify-center text-xs text-theme-text-tertiary">
                No CPU samples in the last hour
              </div>
            )}
          </div>

          {/* Memory Chart */}
          <div className="min-w-0 rounded-lg border border-theme-border-subtle bg-theme-base/35 p-3">
            <div className="mb-1.5 flex items-baseline justify-between gap-2">
              <span className="text-xs font-medium text-theme-text-secondary">Memory</span>
              {latestMem !== null && (
                <span className="font-mono text-xs font-medium text-purple-600 dark:text-purple-400">
                  {formatMemoryBytes(latestMem)}
                </span>
              )}
            </div>
            {memSeries.length > 0 ? (
              <AreaChart
                series={memSeries}
                color="#c084fc"
                fillColor="#c084fc22"
                unit="bytes"
                domain={memDomain}
                stepSeconds={memoryResponse?.stepSeconds}
                referenceLines={memRefLines}
                layout="dashboard"
                height={150}
              />
            ) : (
              <div className="flex h-[150px] items-center justify-center text-xs text-theme-text-tertiary">
                No memory samples in the last hour
              </div>
            )}
          </div>
        </div>
      )}
    </section>
  )
}

interface PodRecentLogsPreviewProps {
  data: any
  canViewLogs?: boolean
  onOpenLogs?: (podName: string, containerName: string, options?: { previous?: boolean }) => void
  onSwitchToLogs?: () => void
}

export function PodRecentLogsPreview({
  data,
  canViewLogs,
  onOpenLogs,
  onSwitchToLogs,
}: PodRecentLogsPreviewProps) {
  const namespace = data?.metadata?.namespace || ''
  const podName = data?.metadata?.name || ''
  const rawInitContainers: any[] | undefined = data?.spec?.initContainers
  const rawContainers: any[] | undefined = data?.spec?.containers
  const rawInitStatuses: any[] | undefined = data?.status?.initContainerStatuses
  const rawContainerStatuses: any[] | undefined = data?.status?.containerStatuses
  const allContainers = useMemo(
    () => [
      ...(rawContainers ?? []).map((c) => ({ name: c.name as string, isInit: false })),
      ...(rawInitContainers ?? []).map((c) => ({ name: c.name as string, isInit: true })),
    ].filter((c) => Boolean(c.name)),
    [rawContainers, rawInitContainers],
  )
  const allStatuses = useMemo(
    () => [...(rawInitStatuses ?? []), ...(rawContainerStatuses ?? [])],
    [rawInitStatuses, rawContainerStatuses],
  )
  const containerNames = useMemo(() => allContainers.map((c) => c.name), [allContainers])

  // Prefer a failing/restarting init container first (when Pod is stuck in init),
  // then an unhealthy app container, then the first app/init container.
  const defaultContainer = useMemo(() => {
    const initStatuses = rawInitStatuses ?? []
    const appStatuses = rawContainerStatuses ?? []
    const failingInit = initStatuses.find(
      (s) =>
        (s.state?.terminated && s.state.terminated.exitCode !== 0) ||
        (s.state?.waiting?.reason && !['PodInitializing', 'ContainerCreating'].includes(s.state.waiting.reason)) ||
        (s.restartCount || 0) > 0,
    )
    if (failingInit?.name) return failingInit.name
    const runningInit = initStatuses.find((s) => s.state?.running)
    if (runningInit?.name && !appStatuses.some((s) => s.state?.running || s.state?.terminated)) {
      return runningInit.name
    }
    const unhealthy = appStatuses.find(
      (s) => !s.ready || (s.restartCount || 0) > 0 || s.state?.waiting?.reason,
    )
    return unhealthy?.name || containerNames[0] || ''
  }, [rawInitStatuses, rawContainerStatuses, containerNames])

  const [selectedContainer, setSelectedContainer] = useState<string>('')
  const activeContainer =
    selectedContainer && containerNames.includes(selectedContainer)
      ? selectedContainer
      : defaultContainer

  const activeStatus = allStatuses.find((s) => s.name === activeContainer)
  const hasPreviousRun =
    (activeStatus?.restartCount || 0) > 0 || Boolean(activeStatus?.lastState?.terminated)
  const hasEverStarted = Boolean(
    activeStatus?.state?.running ||
      activeStatus?.state?.terminated ||
      hasPreviousRun,
  )

  const [previous, setPrevious] = useState(false)
  const effectivePrevious = previous && hasPreviousRun

  const enabled = Boolean(canViewLogs && namespace && podName && activeContainer && hasEverStarted)
  const logsQuery = usePodLogs(
    enabled ? namespace : '',
    enabled ? podName : '',
    {
      container: activeContainer || undefined,
      tailLines: 15,
      previous: effectivePrevious || undefined,
    },
  )

  if (!canViewLogs || containerNames.length === 0) return null

  const rawText = activeContainer ? logsQuery.data?.logs?.[activeContainer] ?? '' : ''
  const lines = rawText
    ? rawText.replace(/\n$/, '').split('\n').slice(-14)
    : []

  const handleOpenFull = () => {
    if (onOpenLogs && podName && activeContainer) {
      onOpenLogs(podName, activeContainer, { previous: effectivePrevious })
    } else {
      onSwitchToLogs?.()
    }
  }

  return (
    <section className="min-w-0 rounded-xl border border-theme-border bg-theme-surface p-4 shadow-theme-sm">
      <div className="mb-2.5 flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2 min-w-0">
          <Terminal className="w-4 h-4 shrink-0 text-theme-text-tertiary" />
          <h2 className="text-xs font-semibold uppercase tracking-wide text-theme-text-secondary">
            Recent Logs
          </h2>
          {containerNames.length > 1 ? (
            <select
              aria-label="Log container"
              value={activeContainer}
              onChange={(e) => {
                setSelectedContainer(e.target.value)
                setPrevious(false)
              }}
              className="rounded-md border border-theme-border bg-theme-elevated px-2 py-0.5 text-xs font-mono text-theme-text-primary focus:outline-none focus:ring-1 focus:ring-accent"
            >
              {allContainers.map((c) => (
                <option key={c.name} value={c.name}>
                  {c.isInit ? `${c.name} (init)` : c.name}
                </option>
              ))}
            </select>
          ) : (
            <span className="font-mono text-[11px] text-theme-text-tertiary">{activeContainer}</span>
          )}
          {hasPreviousRun && (
            <button
              type="button"
              onClick={() => setPrevious((v) => !v)}
              className={clsx(
                'rounded-md border px-2 py-0.5 text-[11px] font-medium transition-colors',
                effectivePrevious
                  ? 'border-amber-500/40 bg-amber-500/15 text-amber-700 dark:text-amber-300'
                  : 'border-theme-border bg-theme-elevated text-theme-text-secondary hover:text-theme-text-primary',
              )}
            >
              Previous crash
            </button>
          )}
        </div>

        <div className="flex items-center gap-2 shrink-0">
          {hasEverStarted && (
            <button
              type="button"
              onClick={() => void logsQuery.refetch()}
              disabled={logsQuery.isFetching}
              aria-label="Refresh recent logs"
              className="rounded p-1 text-theme-text-tertiary hover:bg-theme-hover hover:text-theme-text-primary transition-colors disabled:opacity-50"
            >
              <RefreshCw className={clsx('w-3.5 h-3.5', logsQuery.isFetching && 'animate-spin')} />
            </button>
          )}
          {(onOpenLogs || onSwitchToLogs) && (
            <button
              type="button"
              onClick={handleOpenFull}
              className="inline-flex items-center gap-1 text-xs font-medium text-accent-text hover:underline"
            >
              Open Logs <ArrowRight className="w-3 h-3" />
            </button>
          )}
        </div>
      </div>

      {!hasEverStarted ? (
        <div className="rounded-lg border border-theme-border-subtle bg-theme-base/50 px-3 py-2.5 text-xs text-theme-text-tertiary">
          Container <code className="font-mono text-theme-text-secondary">{activeContainer}</code> has not started yet — logs will appear once it runs.
        </div>
      ) : logsQuery.isLoading ? (
        <div className="rounded-lg border border-theme-border-subtle bg-theme-base/50 px-3 py-4 text-xs text-theme-text-tertiary">
          Loading recent log lines…
        </div>
      ) : logsQuery.error ? (
        <div className="rounded-lg border border-theme-border-subtle bg-theme-base/50 px-3 py-2.5 text-xs text-theme-text-tertiary">
          Could not load logs: {(logsQuery.error as Error).message}
        </div>
      ) : lines.length === 0 ? (
        <div className="rounded-lg border border-theme-border-subtle bg-theme-base/50 px-3 py-2.5 text-xs text-theme-text-tertiary">
          No log output {effectivePrevious ? 'from previous instance' : 'yet'}.
        </div>
      ) : (
        <pre className="max-h-56 overflow-auto rounded-lg border border-theme-border-subtle bg-theme-well px-3 py-2.5 font-mono text-[11px] leading-relaxed text-theme-text-secondary whitespace-pre-wrap break-words">
          {lines.join('\n')}
        </pre>
      )}
    </section>
  )
}
