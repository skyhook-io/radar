import { useQuery } from '@tanstack/react-query'
import type { ServingMetricsResponse } from '@skyhook-io/k8s-ui/types'
import { getApiBase } from './config'
import { ApiError, fetchJSON, usePrometheusStatus, useRadarFeature, type PrometheusTimeRange } from './client'
import { shouldRetryRadarQuery } from './radarFeatures'
import { hasPrometheusCharts } from './prometheusCharts'

const SERVING_WORKLOAD_KINDS = new Set([
  'Pod', 'Deployment', 'StatefulSet', 'DaemonSet', 'ReplicaSet', 'Job', 'CronJob',
])

async function fetchWorkloadServingMetrics(
  path: string,
  signal: AbortSignal,
  base: string,
): Promise<ServingMetricsResponse> {
  try {
    const body = await fetchJSON<ServingMetricsResponse>(path, signal, base)
    if (body.status === 'query_failed') {
      throw new Error(body.reason || body.error || 'Serving metrics unavailable')
    }
    return body
  } catch (err) {
    if (err instanceof ApiError && typeof err.data?.status === 'string') {
      if (err.data.status === 'query_failed') {
        throw new Error(String(err.data.reason || err.data.error || 'Serving metrics unavailable'), { cause: err })
      }
      return err.data as unknown as ServingMetricsResponse
    }
    throw err
  }
}

export function useWorkloadServingMetrics(
  kind: string,
  namespace: string,
  name: string,
  range: PrometheusTimeRange,
) {
  const { support, guard, gatedKey } = useRadarFeature('servingMetrics')
  const { data: promStatus } = usePrometheusStatus()
  const base = getApiBase()
  const promReady = hasPrometheusCharts(promStatus)
  const supported = support === 'supported' && SERVING_WORKLOAD_KINDS.has(kind)
  const path = `/prometheus/serving/workloads/${encodeURIComponent(kind)}/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}?range=${encodeURIComponent(range)}`

  const query = useQuery<ServingMetricsResponse>({
    queryKey: ['serving-metrics', base, kind, namespace, name, range, ...gatedKey],
    queryFn: ({ signal }) => guard(() => fetchWorkloadServingMetrics(path, signal, base)),
    enabled: supported && promReady && Boolean(namespace && name),
    staleTime: 30_000,
    refetchInterval: (q) =>
      q.state.data?.status === 'available' ||
      q.state.data?.status === 'prometheus_unavailable' ||
      q.state.error
        ? 30_000
        : false,
    retry: shouldRetryRadarQuery,
  })

  return { ...query, supported }
}
