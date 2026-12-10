import { useQuery } from '@tanstack/react-query'
import type { Certainty } from '@skyhook-io/k8s-ui'
import type { GPUAdvisoryResponse, GPUTelemetryResponse } from '@skyhook-io/k8s-ui/types/gpu-telemetry'
import type { WorkspaceKindCoverage } from '../components/workspace/coverage'
import { getApiBase } from './config'
import { ApiError, fetchJSON, useCapabilities, useRadarFeature } from './client'
import { shouldRetryRadarQuery } from './radarFeatures'

export type AcceleratorFamily = 'gpu' | 'other_accelerator'

export type AcceleratorUnit =
  | 'gpu'
  | 'mig_slice'
  | 'share'
  | 'vgpu'
  | 'dra_device'
  | 'dra_claim'
  | 'neuron_device'
  | 'neuron_core'
  | 'tpu_chip'
  | 'gaudi_card'
  | 'unknown'

export type AcceleratorSharingMode =
  | 'exclusive'
  | 'mig'
  | 'time_sliced'
  | 'mps'
  | 'hami'
  | 'dra'
  | 'unknown'

export type DiscoverySource =
  | 'nodes'
  | 'pods'
  | 'kueueWorkloads'
  | 'resourceSlices'
  | 'resourceClaims'

export type AttentionSeverity = 'critical' | 'warning'
export type AttentionCategory = 'device' | 'workload'

export type TelemetryState =
  | 'prometheus_unavailable'
  | 'not_queried'
  | 'configured_failed'

export interface CountFact {
  value: number | null
  certainty: Certainty
}

export interface PhysicalGPUInventory {
  total: CountFact
  provableNodes?: number
  observedGpuNodes?: number
}

export interface AcceleratorClass {
  id: string
  family: AcceleratorFamily
  vendor: string
  product: string
  sharing: AcceleratorSharingMode
  sharingFactor?: number
  migProfile?: string
  resourceKey: string
  unit: AcceleratorUnit
  unitLabel: string
  nodes: CountFact
  singleNodeName?: string
  allocatable: CountFact
  requested: CountFact
  attentionCount: number
}

export interface GPUAttentionItem {
  id: string
  severity: AttentionSeverity
  reason: string
  title: string
  message?: string
  kind: string
  group?: string
  namespace?: string
  name: string
  category: AttentionCategory
}

export interface GPUDeviceRow {
  id: string
  nodeName: string
  poolName?: string
  nodeAccessible: boolean
  classId: string
  family: AcceleratorFamily
  vendor: string
  product: string
  sharing: AcceleratorSharingMode
  sharingFactor?: number
  migProfile?: string
  resourceKey: string
  unit: AcceleratorUnit
  unitLabel: string
  allocatable: CountFact
  requested: CountFact
  pods: CountFact
  nodeReady?: boolean
  unschedulable?: boolean
  issues: GPUAttentionItem[]
}

export interface GPUTelemetryStatus {
  state: TelemetryState
  detail: string
}

export interface GPUWaitingSummary {
  unscheduledGpuPods: CountFact
}

export interface GPUWorkloadsScopeSummary {
  total: number
  lowerBound: boolean
  selectedNamespaces: string[]
}

export interface GPUWorkspaceSidebarResponse {
  context: string
  discovered: boolean
}

export interface GPUWorkspaceResponse {
  context: string
  generatedAt: string
  discovered: boolean
  discoverySources: DiscoverySource[]
  capacityAccessible: boolean
  forcedNamespace?: string
  coverage: Record<string, WorkspaceKindCoverage>
  physicalInventory: PhysicalGPUInventory
  classes: AcceleratorClass[]
  attention: GPUAttentionItem[]
  attentionTotal: number
  attentionLowerBound: boolean
  deviceAttentionCount: number
  workloadAttentionCount: number
  waiting: GPUWaitingSummary
  telemetry?: GPUTelemetryStatus
  workloadsInScope?: GPUWorkloadsScopeSummary
}

export interface GPUDevicesResponse {
  context: string
  generatedAt: string
  items: GPUDeviceRow[]
  total: number
  limit: number
  offset: number
  hasMore: boolean
  classes: AcceleratorClass[]
  coverage: Record<string, WorkspaceKindCoverage>
}

export interface GPUWorkloadRequestEntry {
  classId?: string
  product?: string
  sharing: AcceleratorSharingMode
  resourceKey: string
  unit: AcceleratorUnit
  unitLabel: string
  quantity: number
}

export interface GPUWorkloadRef {
  kind: string
  group?: string
  namespace?: string
  name: string
}

export interface GPUWorkloadRow {
  id: string
  ref: GPUWorkloadRef
  podCount: number
  runningPods: number
  pendingPods: number
  unknownPods: number
  status: 'running' | 'pending' | 'degraded'
  requests: GPUWorkloadRequestEntry[]
  nodes: string[]
  nodeCount: number
  issues: GPUAttentionItem[]
}

export interface GPUWorkloadsResponse {
  context: string
  generatedAt: string
  items: GPUWorkloadRow[]
  total: number
  visibleTotal: number
  limit: number
  offset: number
  hasMore: boolean
  classes: AcceleratorClass[]
  selectedNamespaces: string[]
  forcedNamespace?: string
  coverage: Record<string, WorkspaceKindCoverage>
}

export function useGPUSidebarDiscovery(options?: { enabled?: boolean }) {
  const { guard, gatedKey } = useRadarFeature('gpuWorkspace')
  const base = getApiBase()
  return useQuery<GPUWorkspaceSidebarResponse>({
    queryKey: ['gpus', 'sidebar', base, ...gatedKey],
    queryFn: ({ signal }) =>
      guard(() => fetchJSON<GPUWorkspaceSidebarResponse>('/gpus/workspace?view=sidebar', signal, base)),
    enabled: options?.enabled ?? true,
    staleTime: 60_000,
    refetchInterval: 60_000,
    placeholderData: (prev, prevQuery) => (prevQuery?.queryKey[2] === base ? prev : undefined),
    retry: shouldRetryRadarQuery,
  })
}

export function useGPUWorkspace(
  namespaces: string[] = [],
  options?: { enabled?: boolean },
) {
  const { guard, gatedKey } = useRadarFeature('gpuWorkspace')
  const base = getApiBase()
  const nsKey = [...namespaces].sort().join(',')
  return useQuery<GPUWorkspaceResponse>({
    queryKey: ['gpus', 'workspace', base, nsKey, ...gatedKey],
    queryFn: ({ signal }) =>
      guard(() => {
        const qs = nsKey ? `?namespaces=${encodeURIComponent(nsKey)}` : ''
        return fetchJSON<GPUWorkspaceResponse>(`/gpus/workspace${qs}`, signal, base)
      }),
    enabled: options?.enabled ?? true,
    staleTime: 10_000,
    refetchInterval: 30_000,
    placeholderData: (prev, prevQuery) =>
      prevQuery?.queryKey[2] === base && prevQuery?.queryKey[3] === nsKey ? prev : undefined,
    retry: shouldRetryRadarQuery,
  })
}

export function useGPUDevices(
  params: { classId?: string; q?: string; limit?: number; offset?: number },
  options?: { enabled?: boolean },
) {
  const { guard, gatedKey } = useRadarFeature('gpuWorkspace')
  const base = getApiBase()
  const classId = params.classId?.trim() || ''
  const q = params.q?.trim() || ''
  const limit = params.limit ?? 50
  const offset = params.offset ?? 0
  return useQuery<GPUDevicesResponse>({
    queryKey: ['gpus', 'devices', base, classId, q, limit, offset, ...gatedKey],
    queryFn: ({ signal }) =>
      guard(() => {
        const qs = new URLSearchParams()
        if (classId) qs.set('class', classId)
        if (q) qs.set('q', q)
        qs.set('limit', String(limit))
        qs.set('offset', String(offset))
        return fetchJSON<GPUDevicesResponse>(`/gpus/devices?${qs}`, signal, base)
      }),
    enabled: options?.enabled ?? true,
    staleTime: 10_000,
    refetchInterval: 30_000,
    placeholderData: (prev, prevQuery) =>
      prevQuery?.queryKey[2] === base &&
      prevQuery?.queryKey[3] === classId &&
      prevQuery?.queryKey[4] === q &&
      prevQuery?.queryKey[5] === limit &&
      prevQuery?.queryKey[6] === offset
        ? prev
        : undefined,
    retry: shouldRetryRadarQuery,
  })
}

export function useGPUWorkloads(
  params: { namespaces: string[]; classId?: string; q?: string; limit?: number; offset?: number },
  options?: { enabled?: boolean },
) {
  const { guard, gatedKey } = useRadarFeature('gpuWorkspace')
  const base = getApiBase()
  const nsKey = [...params.namespaces].sort().join(',')
  const classId = params.classId?.trim() || ''
  const q = params.q?.trim() || ''
  const limit = params.limit ?? 50
  const offset = params.offset ?? 0
  return useQuery<GPUWorkloadsResponse>({
    queryKey: ['gpus', 'workloads', base, nsKey, classId, q, limit, offset, ...gatedKey],
    queryFn: ({ signal }) =>
      guard(() => {
        const qs = new URLSearchParams()
        if (nsKey) qs.set('namespaces', nsKey)
        if (classId) qs.set('class', classId)
        if (q) qs.set('q', q)
        qs.set('limit', String(limit))
        qs.set('offset', String(offset))
        return fetchJSON<GPUWorkloadsResponse>(`/gpus/workloads?${qs}`, signal, base)
      }),
    enabled: options?.enabled ?? true,
    staleTime: 10_000,
    refetchInterval: 30_000,
    placeholderData: (prev, prevQuery) =>
      prevQuery?.queryKey[2] === base &&
      prevQuery?.queryKey[3] === nsKey &&
      prevQuery?.queryKey[4] === classId &&
      prevQuery?.queryKey[5] === q &&
      prevQuery?.queryKey[6] === limit &&
      prevQuery?.queryKey[7] === offset
        ? prev
        : undefined,
    retry: shouldRetryRadarQuery,
  })
}

// access_denied (403) and some query_failed (502/503) answers arrive as error
// statuses whose body is still the telemetry contract, so the strip can name them.
async function fetchGPUBody<T>(path: string, signal: AbortSignal, base: string): Promise<T> {
  try {
    return await fetchJSON<T>(path, signal, base)
  } catch (err) {
    if (err instanceof ApiError && typeof err.data?.status === 'string' && Array.isArray(err.data.devices)) {
      return err.data as unknown as T
    }
    throw err
  }
}

// query_failed (also sent as 200) says nothing about the GPUs, so it is an error:
// the last good readings stay on screen under the failed-refresh notice.
async function fetchGPUTelemetry<T extends { status: string; reason?: string; error?: string } = GPUTelemetryResponse>(path: string, signal: AbortSignal, base: string): Promise<T> {
  const body = await fetchGPUBody<T>(path, signal, base)
  if (body.status === 'query_failed') throw new Error(body.reason || body.error || 'GPU activity unavailable')
  return body
}

function useGPUTelemetry(path: string, enabled: boolean) {
  const { support, guard, gatedKey } = useRadarFeature('gpuTelemetry')
  const base = getApiBase()
  const supported = support === 'supported'
  const query = useQuery<GPUTelemetryResponse>({
    queryKey: ['gpu-telemetry', base, path, ...gatedKey],
    queryFn: ({ signal }) => guard(() => fetchGPUTelemetry(path, signal, base)),
    enabled: enabled && supported,
    staleTime: 15_000,
    refetchInterval: 30_000,
    retry: shouldRetryRadarQuery,
  })
  return { ...query, supported }
}

export function useNodeGPUTelemetry(name: string | undefined, enabled: boolean) {
  return useGPUTelemetry(`/prometheus/gpu/nodes/${encodeURIComponent(name ?? '')}`, enabled && Boolean(name))
}

export function useWorkloadGPUTelemetry(kind: string, namespace: string, name: string, enabled: boolean) {
  const path = `/prometheus/gpu/workloads/${encodeURIComponent(kind)}/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}`
  return useGPUTelemetry(path, enabled && Boolean(kind && namespace && name))
}

// The efficiency advisory: read only while this Radar's operator turned it on.
// validation (the operator's validation mode) also shows why GPUs did not
// fire; a Radar that does not say so gets firing GPUs only.
function useGPUAdvisory(path: string, enabled: boolean) {
  const { data: capabilities } = useCapabilities()
  const { support, guard, gatedKey } = useRadarFeature('gpuAdvisory')
  const base = getApiBase()
  const on = capabilities?.gpuAdvisory === true && support === 'supported'
  const query = useQuery<GPUAdvisoryResponse>({
    queryKey: ['gpu-advisory', base, path, ...gatedKey],
    queryFn: ({ signal }) => guard(() => fetchGPUTelemetry<GPUAdvisoryResponse>(path, signal, base)),
    enabled: enabled && on,
    staleTime: 60_000,
    refetchInterval: 5 * 60_000,
    retry: shouldRetryRadarQuery,
  })
  return { ...query, on, validation: capabilities?.gpuAdvisoryValidation === true }
}

export function useWorkloadGPUAdvisory(kind: string, namespace: string, name: string, enabled: boolean) {
  const path = `/prometheus/gpu/workloads/${encodeURIComponent(kind)}/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}/advisory`
  return useGPUAdvisory(path, enabled && Boolean(kind && namespace && name))
}

export function useNodeGPUAdvisory(name: string | undefined, enabled: boolean) {
  return useGPUAdvisory(`/prometheus/gpu/nodes/${encodeURIComponent(name ?? '')}/advisory`, enabled && Boolean(name))
}
