import type { ClusterScope } from './cluster-scope'

/** Mirrors the GPU telemetry wire types in internal/prometheus/gpu.go. */
export type GPUTelemetryState =
  | 'available'
  | 'prometheus_unavailable'
  | 'query_failed'
  | 'access_denied'
  | 'scope_unprovable'
  | 'exporter_absent'
  | 'no_series_for_target'

/** The engine's modes plus `dra` from the accelerator inventory; any other value reads as unknown. */
export type GPUSharingMode = 'exclusive' | 'mig' | 'time_sliced' | 'mps' | 'hami' | 'dra' | 'unknown'

export type GPUAttributionProvenance = 'uid_verified' | 'name_matched' | 'device_only'

export type GPUMetricFamily = 'gr_engine_util_ratio' | 'gr_engine_active' | 'dev_gpu_util_ratio' | 'dev_gpu_util'

export interface GPUPodRef {
  namespace: string
  name: string
  uid?: string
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
  sharingMode: GPUSharingMode | string
  readingScope: 'pod' | 'device'
  provenance: GPUAttributionProvenance | string
  pod?: GPUPodRef
  podAccessWithheld?: boolean
  podUidMismatch?: boolean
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
}

export interface GPUTelemetryResponse {
  status: GPUTelemetryState | string
  reason?: string
  error?: string
  target: { scope: 'cluster' | 'node' | 'workload'; kind?: string; namespace?: string; name?: string }
  schema: string
  clusterScope?: ClusterScope
  evaluatedAt: number
  physicalDeviceCount: number
  logicalDeviceCount: number
  pods?: number
  podsTotal?: number
  devices: GPUDeviceTelemetry[]
}
