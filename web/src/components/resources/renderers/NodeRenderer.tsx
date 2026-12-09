import { hasPrometheusCharts } from '../../../api/prometheusCharts'
import { NodeRenderer as BaseNodeRenderer } from '@skyhook-io/k8s-ui/components/resources/renderers/NodeRenderer'
import { useNavigate } from 'react-router-dom'
import { getVisibleLiveMetrics, isLiveMetricsUnavailable, shouldFetchLiveMetrics, useNodeAllocated, useNodeRemovalPlan, useNodeMetrics, useNodeMetricsHistory, usePrometheusResourceMetrics, usePrometheusStatus } from '../../../api/client'
import { getNodeLifecycle } from '@skyhook-io/k8s-ui/utils/node-lifecycle'
import { getExtendedCapacityRows, hasAcceleratorCapacity, isDcgmGpuKey } from '@skyhook-io/k8s-ui/utils/extended-resources'
import { useNodeGPUTelemetry } from '../../../api/gpus'
import { RefreshFailedNotice } from '../../workspace/layout'
import { serializeColumnFilters } from '../resource-utils'

interface NodeRendererProps {
  data: any
  relationships?: { pods?: any[] }
  expanded?: boolean
}

export function NodeRenderer({ data, relationships, expanded }: NodeRendererProps) {
  const navigate = useNavigate()
  const nodeName = data.metadata?.name
  const nodeUid = data.metadata?.uid
  const lifecycle = getNodeLifecycle(data)
  const removalPlan = useNodeRemovalPlan(nodeName, lifecycle.removing)
  const shouldFetchAllocated = hasAcceleratorCapacity(data.status?.capacity, data.status?.allocatable)
  const allocatedQuery = useNodeAllocated(nodeName, nodeUid, shouldFetchAllocated)
  const hasDcgmGpus = getExtendedCapacityRows(data.status?.capacity, data.status?.allocatable).some((row) => row.isGpu && isDcgmGpuKey(row.key))
  const gpuQuery = useNodeGPUTelemetry(nodeName, hasDcgmGpus)

  // Fetch node metrics
  const metricsHistoryQuery = useNodeMetricsHistory(nodeName)
  const { data: metricsHistory } = metricsHistoryQuery
  const historyMetricsUnavailable = metricsHistory?.metricsUnavailable === true
  const liveMetricsEnabled = shouldFetchLiveMetrics(metricsHistoryQuery.isFetched || metricsHistoryQuery.isError, historyMetricsUnavailable)
  const { data: metrics } = useNodeMetrics(nodeName, { enabled: liveMetricsEnabled })
  const metricsUnavailable = historyMetricsUnavailable || isLiveMetricsUnavailable(liveMetricsEnabled, metrics)
  const visibleMetrics = getVisibleLiveMetrics(liveMetricsEnabled, metricsUnavailable, metrics)

  // Determine whether to hide metrics-server section (Prometheus has data)
  const { data: prometheusStatus } = usePrometheusStatus()
  const prometheusConnected = hasPrometheusCharts(prometheusStatus)
  const { data: prometheusCPU, isLoading: prometheusCPULoading, error: prometheusCPUError } = usePrometheusResourceMetrics(
    'Node', '', nodeName ?? '', 'cpu', '1h', prometheusConnected,
  )
  const prometheusHasCPU = !prometheusCPUError && (prometheusCPU?.result?.series?.some(
    s => s.dataPoints?.length > 0,
  ) ?? false)
  const hideMetricsServer = prometheusHasCPU || (prometheusConnected && prometheusCPULoading)

  return (
    <BaseNodeRenderer
      data={data}
      expanded={expanded}
      removalPlan={removalPlan.data}
      removalPlanLoading={removalPlan.isLoading}
      removalPlanError={removalPlan.error?.message}
      relationships={relationships}
      onViewPods={nodeName ? () => {
        const params = new URLSearchParams()
        params.set('filters', serializeColumnFilters({ node: [nodeName] }))
        navigate(`/resources/pods?${params.toString()}`)
      } : undefined}
      metrics={visibleMetrics}
      metricsHistory={metricsHistory}
      metricsUnavailable={metricsUnavailable}
      hideMetricsServer={hideMetricsServer}
      allocated={allocatedQuery.data}
      allocatedUnavailable={allocatedQuery.isError && !allocatedQuery.unsupported}
      allocatedError={allocatedQuery.isError && !allocatedQuery.unsupported ? allocatedQuery.error?.message : undefined}
      allocatedUnsupported={allocatedQuery.unsupported}
      allocatedUpgrade={allocatedQuery.upgrade ?? undefined}
      gpuTelemetry={hasDcgmGpus && gpuQuery.supported
        ? { data: gpuQuery.data, loading: gpuQuery.isLoading, error: gpuQuery.error?.message, refreshNotice: <RefreshFailedNotice queries={[gpuQuery]} />, updatedAt: gpuQuery.dataUpdatedAt }
        : undefined}
    />
  )
}
