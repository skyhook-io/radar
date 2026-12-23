import { useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { ServingMetricsPanel } from '@skyhook-io/k8s-ui/components/resources/ServingMetricsPanel'
import { workloadRequestsAccelerator } from '@skyhook-io/k8s-ui/utils/extended-resources'
import type { PrometheusTimeRange } from '../../api/client'
import { TIME_RANGES } from './PrometheusCharts'
import { useWorkloadServingMetrics } from '../../api/serving'
import { RefreshFailedNotice } from '../workspace/layout'

export function WorkloadServingMetrics({
  kind,
  namespace,
  name,
  range: rangeProp,
  resource,
}: {
  kind: string
  namespace: string
  name: string
  range?: PrometheusTimeRange
  resource?: unknown
}) {
  const [searchParams] = useSearchParams()
  const range =
    rangeProp ??
    (TIME_RANGES.find((opt) => opt.value === searchParams.get('metricsRange'))?.value ?? '1h')
  const query = useWorkloadServingMetrics(kind, namespace, name, range)
  const targetKey = `${kind}/${namespace}/${name}`
  const [detectedKey, setDetectedKey] = useState<string | null>(null)
  if (query.data?.status === 'available' && query.data.engine !== 'none' && detectedKey !== targetKey) {
    setDetectedKey(targetKey)
  }

  if (!query.supported) return null
  const showDiagnosticStates =
    workloadRequestsAccelerator(resource) || detectedKey === targetKey
  return (
    <ServingMetricsPanel
      input={{
        data: query.data,
        error: query.error?.message,
        refreshNotice: <RefreshFailedNotice queries={[query]} />,
        showDiagnosticStates,
      }}
    />
  )
}
