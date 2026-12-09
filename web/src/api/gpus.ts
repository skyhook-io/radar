import { useQuery } from '@tanstack/react-query'
import type { Certainty } from '@skyhook-io/k8s-ui'
import type { WorkspaceKindCoverage } from '../components/workspace/coverage'
import { getApiBase } from './config'
import { fetchJSON, useRadarFeature } from './client'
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
  /** Node capacity for resourceKey; capacity minus allocatable = units the device plugin marked unhealthy. */
  capacity?: CountFact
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

/** One piece of the GPU software stack, summed over the DaemonSets that provide it. */
export interface GPUStackComponent {
  key: string
  label: string
  desired: number
  ready: number
  daemonSets: { namespace: string; name: string }[]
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
  /** Null when DaemonSets are unreadable; empty when no GPU software DaemonSets were found. */
  stack?: GPUStackComponent[] | null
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
  /** Start of the longest-running GPU Pod: how long the workload has held its accelerators. */
  runningSince?: string
  /** When the longest-waiting unbound GPU Pod started waiting to be scheduled. */
  waitingSince?: string
  /** Accelerator units requested by Running Pods. */
  heldUnits?: number
  /** Pending Pods with no node yet, and the units they request (bound Pending Pods already hold theirs). */
  waitingPods?: number
  waitingUnits?: number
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
