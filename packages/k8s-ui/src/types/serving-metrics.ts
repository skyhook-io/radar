import type { TimeSeries } from '../components/charts/types'
import type { ClusterScope } from './cluster-scope'

export type ServingEngine = 'none' | 'vllm' | 'sglang'

export type ServingMetricsState =
  | 'available'
  | 'prometheus_unavailable'
  | 'no_serving_series'
  | 'scope_unprovable'
  | 'access_denied'
  | 'query_failed'

export type ServingPanelState = 'available' | 'no_traffic' | 'unavailable' | 'query_failed'

export interface ServingMetricPanel {
  label: string
  unit: string
  state: ServingPanelState
  metrics?: string[]
  reason?: string
  incomplete?: boolean
  series: TimeSeries[]
}

export interface ServingMetricsPanels {
  cacheOccupancy: ServingMetricPanel
  waitingQueue: ServingMetricPanel
  ttft: ServingMetricPanel
}

export interface ServingTarget {
  kind: string
  namespace: string
  name: string
}

export interface ServingMetricsResponse {
  status: ServingMetricsState
  engine: ServingEngine
  reason?: string
  error?: string
  target: ServingTarget
  range?: string
  start?: number
  end?: number
  stepSeconds?: number
  rateWindowSeconds?: number
  pods?: number
  podsTotal?: number
  clusterScope?: ClusterScope
  panels?: ServingMetricsPanels
}
