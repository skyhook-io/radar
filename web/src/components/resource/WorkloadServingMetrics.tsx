import { useSearchParams } from 'react-router-dom'
import { ServingMetricsPanel } from '@skyhook-io/k8s-ui/components/resources/ServingMetricsPanel'
import type { PrometheusTimeRange } from '../../api/client'
import { TIME_RANGES } from './PrometheusCharts'
import { useWorkloadServingMetrics } from '../../api/serving'
import { RefreshFailedNotice } from '../workspace/layout'

export function WorkloadServingMetrics({
  kind,
  namespace,
  name,
  range: rangeProp,
}: {
  kind: string
  namespace: string
  name: string
  range?: PrometheusTimeRange
}) {
  const [searchParams] = useSearchParams()
  const range =
    rangeProp ??
    (TIME_RANGES.find((opt) => opt.value === searchParams.get('metricsRange'))?.value ?? '1h')
  const query = useWorkloadServingMetrics(kind, namespace, name, range)
  if (!query.supported) return null
  return (
    <ServingMetricsPanel
      input={{
        data: query.data,
        error: query.error?.message,
        refreshNotice: <RefreshFailedNotice queries={[query]} />,
      }}
    />
  )
}
