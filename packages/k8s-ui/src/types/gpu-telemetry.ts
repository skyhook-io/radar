import type { IssueReviewedAction } from '../components/issues/types'
import type { ClusterScope } from './cluster-scope'

/** Mirrors the GPU telemetry wire types in internal/prometheus/gpu.go. */
export type GPUTelemetryState =
  | 'available'
  | 'prometheus_unavailable'
  | 'query_failed'
  | 'access_denied'
  | 'scope_unprovable'
  | 'no_dcgm_series'
  | 'no_series_for_target'
  | 'no_gpu_requested'

/** pkg/accelerators.SharingMode; telemetry never emits `dra`. Any other value reads as unknown. */
export type GPUSharingMode = 'exclusive' | 'mig' | 'time_sliced' | 'mps' | 'hami' | 'dra' | 'unknown'

export type GPUAttributionProvenance = 'uid_verified' | 'pod_label_only' | 'device_only'

export type GPUMetricFamily = 'gr_engine_util_ratio' | 'gr_engine_active' | 'dev_gpu_util_ratio' | 'dev_gpu_util'

export interface GPUPodRef {
  namespace: string
  name: string
  uid?: string
}

/** One step of a range read; a missing value is a gap, never 0. */
export interface GPUSamplePoint {
  timestamp: number
  computePercent?: number
  fbUsedBytes?: number
  fbFreeBytes?: number
  /** Only when computePercent comes from another metric than the device's computeMetricFamily. */
  computeMetricFamily?: GPUMetricFamily | string
}

export interface GPUDeviceTelemetry {
  node: string
  gpu?: string
  device?: string
  uuid?: string
  modelName?: string
  migInstanceId?: string
  migComputeInstanceId?: string
  migProfile?: string
  sharing: GPUSharingMode | string
  /** `sharing` is unknown only because the readings include replaced Pods. */
  sharingUnknownFromPreviousPods?: boolean
  readingScope: 'pod' | 'device'
  provenance: GPUAttributionProvenance | string
  pod?: GPUPodRef
  podAccessWithheld?: boolean
  attributionMismatch?: boolean
  coResidentPods?: GPUPodRef[]
  coResidentWithheld?: number
  computePercent?: number
  computeMetricFamily?: GPUMetricFamily | string
  fbUsedBytes?: number
  fbFreeBytes?: number
  fbTotalBytes?: number
  lastSampleTimestamp: number
  firstSampleTimestamp?: number
  sampleAgeSeconds: number
  fresh: boolean
  sampleCount: number
  /** Only on range reads. */
  samples?: GPUSamplePoint[]
}

export interface GPUTelemetryResponse {
  status: GPUTelemetryState | string
  reason?: string
  error?: string
  target: { scope: 'cluster' | 'node' | 'workload'; kind?: string; namespace?: string; name?: string }
  schema: string
  clusterScope?: ClusterScope
  evaluatedAt: number
  /** Range reads only, Unix seconds. */
  start?: number
  end?: number
  stepSeconds?: number
  /** Which Pods a range read with previousPods covers. */
  history?: { mode: 'workload-history' | 'current-pods' | 'unavailable'; reason?: string }
  /** Only on `available` answers. */
  observedPhysicalDeviceCount?: number
  pods?: number
  podsTotal?: number
  devices: GPUDeviceTelemetry[]
}

/** Mirrors the efficiency advisory wire types in internal/prometheus/gpu_advisory.go; reasons come from pkg/gpuadvisory. */
export interface GPUAdvisoryDevice {
  node: string
  gpu?: string
  uuid?: string
  modelName?: string
  migProfile?: string
  migInstanceId?: string
  migComputeInstanceId?: string
  sharing: GPUSharingMode | string
  pod?: GPUPodRef
  /** Set on a firing GPU in a node read: the Pod's controller, as far as the caller can read it. */
  workload?: { kind: string; group?: string; name: string }
  computeMetricFamily?: GPUMetricFamily | string
  fire: boolean
  reason?: string
  windowStart?: number
  windowEnd?: number
  p50Percent?: number
  p95Percent?: number
  vramUsedBytes?: number
}

export interface GPUAdvisoryResponse {
  status: GPUTelemetryState | string
  reason?: string
  error?: string
  windowSeconds: number
  thresholdPercent: number
  pods?: number
  podsTotal?: number
  devices: GPUAdvisoryDevice[]
  /** Set only when every GPU of a Deployment or StatefulSet fired: its reviewed scale action. */
  reviewedActions?: IssueReviewedAction[]
}
