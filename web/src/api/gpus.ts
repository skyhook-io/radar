import { useQuery } from '@tanstack/react-query'
import type { Certainty } from '@skyhook-io/k8s-ui'
import type { GPUAdvisoryDevice, GPUAdvisoryResponse, GPUTelemetryResponse } from '@skyhook-io/k8s-ui/types/gpu-telemetry'
import type { WorkspaceKindCoverage } from '../components/workspace/coverage'
import { getApiBase } from './config'
import { ApiError, fetchJSON, useCapabilities, useRadarFeature, type PrometheusTimeRange } from './client'
import { shouldRetryRadarQuery } from './radarFeatures'
import { useIsFeatureDisabled } from '../context/NavCustomization'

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

export type GPUPresence = 'positive' | 'checked_empty' | 'unchecked'

export type AttentionSeverity = 'critical' | 'warning'
export type AttentionCategory = 'device' | 'workload'

export type PrometheusAvailabilityState =
  | 'connected'
  | 'configured_failed'
  | 'absent'
  | 'unknown'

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
  unallocated: CountFact
  maxNodeUnallocated?: number
  unavailableUnallocated?: number
  excessRequested?: CountFact
  notAllocatable?: number
  taintedCount?: number
  poolIncomplete?: boolean
  poolDuplicate?: boolean
  unquantified?: boolean
  attentionCount: number
}

export interface GPUAttentionTarget {
  kind: string
  group?: string
  namespace?: string
  name: string
}

export interface PendingResourceRequest {
  resourceKey: string
  quantity: number
}

export interface GPUAttentionFault {
  id: string
  severity: AttentionSeverity
  reason: string
  title: string
}

export interface GPUAttentionAffectedPod {
  namespace: string
  name: string
  message?: string
  workload?: GPUAttentionTarget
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
  affectedCount?: number
  perPodRequestedGpus?: number
  requestedByKey?: PendingResourceRequest[]
  waitingSince?: string
  issueTarget?: GPUAttentionTarget
  /** A faulted Node's other accelerator faults; absent on an older Radar. */
  moreFaults?: GPUAttentionFault[]
  /** Readable Pods on a faulted Node with an unhealthy device; absent on an older Radar. */
  affectedPods?: GPUAttentionAffectedPod[]
}

export interface GPUDeviceRow {
  id: string
  nodeName: string
  nodeUid?: string
  poolName?: string
  sliceName?: string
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
  notAllocatable?: number
  taintedCount?: number
  poolIncomplete?: boolean
  poolDuplicate?: boolean
  unquantified?: boolean
  requested: CountFact
  pods: CountFact
  nodeReady?: boolean
  unschedulable?: boolean
  nodePending?: { label: string; level: 'degraded' | 'unhealthy' }
  issues: GPUAttentionItem[]
}

export interface GPUPrometheusStatus {
  state: PrometheusAvailabilityState
  detail: string
}

export interface GPUStackComponentRef {
  namespace: string
  name: string
  readOnly?: boolean
}

export interface GPUStackComponent {
  key: string
  label: string
  desired: number
  ready: number
  daemonSets: GPUStackComponentRef[]
}

export interface GPUWaitingSummary {
  unscheduledGpuPods: CountFact
  unscheduledRequestsByKey?: PendingResourceRequest[]
  kueueAwaitingWorkloads?: CountFact
}

export interface GPUHolderUnit {
  unit: AcceleratorUnit
  unitLabel: string
  quantity: number
}

export interface GPUHolderRow {
  ref: GPUWorkloadRef
  pods: number
  gpus: number
  product?: string
  otherUnits?: GPUHolderUnit[]
  runningSince?: string
}

export interface GPUNamespaceHolderRow {
  namespace: string
  workloads: number
  pods: number
  gpus: number
  product?: string
  otherUnits?: GPUHolderUnit[]
  runningSince?: string
}

export interface GPUOverviewHolders {
  byWorkload: GPUHolderRow[]
  totalWorkloads: number
  byNamespace: GPUNamespaceHolderRow[]
  totalNamespaces: number
  lowerBound: boolean
  workloadMixedUnitFallback?: boolean
  namespaceMixedUnitFallback?: boolean
  omittedNonExclusiveWorkloads?: number
  omittedNonExclusiveNamespaces?: number
}

export interface GPUWorkloadsScopeSummary {
  total: number
  attentionCount?: number
  lowerBound: boolean
  selectedNamespaces: string[]
}

export interface GPUWorkspaceSidebarResponse {
  context: string
  discovered: boolean
  presence?: GPUPresence
}

export interface GPUWorkspaceResponse {
  context: string
  generatedAt: string
  discovered: boolean
  discoverySources: DiscoverySource[]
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
  prometheus?: GPUPrometheusStatus
  stack?: GPUStackComponent[]
  workloadsInScope?: GPUWorkloadsScopeSummary
  holders?: GPUOverviewHolders
  /** True when the caller can list Nodes but lacks get Nodes (avoid Node drawer/resource-get dead ends). */
  nodeReadOnly?: boolean
  /** True when /capacity/demand is accessible (Karpenter NodePools detected and readable). */
  capacityDemandAccessible: boolean
  /** True when any readable Pod (including gated/bound) or Kueue Workload has unresolved DRA demand. */
  unresolvedDemand?: boolean
}

export interface GPUTelemetrySort {
  key: 'compute' | 'memory'
  dir: 'asc' | 'desc'
}

/** The sort Radar applied over every matching row; evaluatedAt is its fleet read's. */
export type GPUAppliedSort = GPUTelemetrySort & { evaluatedAt: number }

export interface GPUDevicesResponse {
  context: string
  generatedAt: string
  discovered?: boolean
  items: GPUDeviceRow[]
  total: number
  limit: number
  offset: number
  hasMore: boolean
  classes: AcceleratorClass[]
  coverage: Record<string, WorkspaceKindCoverage>
  unresolvedDemand?: boolean
  /** True when the caller can list Nodes but lacks get Nodes (disable Node drawer click). */
  nodeReadOnly?: boolean
  /** True when the caller can list DRA ResourceSlices but lacks get ResourceSlices. */
  sliceReadOnly?: boolean
  sort?: GPUAppliedSort
}

export interface GPUWorkloadRequestEntry {
  id: string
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

export interface GPUFractionalRequestEntry {
  provider: 'kai' | 'hami'
  label: string
  pods: number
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
  fractionalRequests?: GPUFractionalRequestEntry[]
  nodes: string[]
  nodeCount: number
  issues: GPUAttentionItem[]
  /** The root's UID; absent from an older Radar. */
  uid?: string
  kueueWorkload?: string
  /** Absent from an older Radar. */
  kueueWorkloadUid?: string
  kaiQueue?: string
}

export interface GPUWorkloadsResponse {
  context: string
  generatedAt: string
  discovered?: boolean
  items: GPUWorkloadRow[]
  total: number
  visibleTotal: number
  limit: number
  offset: number
  hasMore: boolean
  classes: AcceleratorClass[]
  selectedNamespaces: string[]
  forcedNamespace?: string
  unresolvedDemand?: boolean
  coverage: Record<string, WorkspaceKindCoverage>
  sort?: GPUAppliedSort
}

/**
 * Shared gate for all curated GPU surfaces (workspace, DCGM telemetry, and
 * future GPU advisory hooks): false when the embedding host disabled `'gpus'`.
 */
export function useGPUsFeatureEnabled(): boolean {
  return !useIsFeatureDisabled('gpus')
}

export function useGPUSidebarDiscovery(options?: { enabled?: boolean }) {
  const gpusEnabled = useGPUsFeatureEnabled()
  const { guard, gatedKey } = useRadarFeature('gpuWorkspace')
  const base = getApiBase()
  return useQuery<GPUWorkspaceSidebarResponse>({
    queryKey: ['gpus', 'sidebar', base, ...gatedKey],
    queryFn: ({ signal }) =>
      guard(() => fetchJSON<GPUWorkspaceSidebarResponse>('/gpus/workspace?view=sidebar', signal, base)),
    enabled: gpusEnabled && (options?.enabled ?? true),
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
  const gpusEnabled = useGPUsFeatureEnabled()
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
    enabled: gpusEnabled && (options?.enabled ?? true),
    staleTime: 10_000,
    refetchInterval: 30_000,
    placeholderData: (prev, prevQuery) =>
      prevQuery?.queryKey[2] === base && prevQuery?.queryKey[3] === nsKey ? prev : undefined,
    retry: shouldRetryRadarQuery,
  })
}

// The sort is a list key's only object, and only a sorted list has one.
function sameSort(queryKey: readonly unknown[], sort?: GPUTelemetrySort): boolean {
  const prev = queryKey.find((part) => typeof part === 'object') as GPUTelemetrySort | undefined
  return prev?.key === sort?.key && prev?.dir === sort?.dir
}

export function useGPUDevices(
  params: { classId?: string; q?: string; sort?: GPUTelemetrySort; limit?: number; offset?: number },
  options?: { enabled?: boolean },
) {
  const gpusEnabled = useGPUsFeatureEnabled()
  const { guard, gatedKey } = useRadarFeature('gpuWorkspace')
  const base = getApiBase()
  const classId = params.classId?.trim() || ''
  const q = params.q?.trim() || ''
  const limit = params.limit ?? 50
  const offset = params.offset ?? 0
  return useQuery<GPUDevicesResponse>({
    queryKey: ['gpus', 'devices', base, classId, q, limit, offset, ...gatedKey, ...(params.sort ? [params.sort] : [])],
    queryFn: ({ signal }) =>
      guard(() => {
        const qs = new URLSearchParams()
        if (classId) qs.set('class', classId)
        if (q) qs.set('q', q)
        if (params.sort) {
          qs.set('sort', params.sort.key)
          qs.set('dir', params.sort.dir)
        }
        qs.set('limit', String(limit))
        qs.set('offset', String(offset))
        return fetchJSON<GPUDevicesResponse>(`/gpus/devices?${qs}`, signal, base)
      }),
    enabled: gpusEnabled && (options?.enabled ?? true),
    staleTime: 10_000,
    refetchInterval: 30_000,
    placeholderData: (prev, prevQuery) =>
      prevQuery?.queryKey[2] === base &&
      prevQuery?.queryKey[3] === classId &&
      prevQuery?.queryKey[4] === q &&
      prevQuery?.queryKey[5] === limit &&
      (prevQuery?.queryKey[6] === offset || !sameSort(prevQuery?.queryKey, params.sort))
        ? prev
        : undefined,
    retry: shouldRetryRadarQuery,
  })
}

export function useGPUWorkloads(
  params: { namespaces: string[]; classId?: string; q?: string; sort?: GPUTelemetrySort; limit?: number; offset?: number },
  options?: { enabled?: boolean },
) {
  const gpusEnabled = useGPUsFeatureEnabled()
  const { guard, gatedKey } = useRadarFeature('gpuWorkspace')
  const base = getApiBase()
  const nsKey = [...params.namespaces].sort().join(',')
  const classId = params.classId?.trim() || ''
  const q = params.q?.trim() || ''
  const limit = params.limit ?? 50
  const offset = params.offset ?? 0
  return useQuery<GPUWorkloadsResponse>({
    queryKey: ['gpus', 'workloads', base, nsKey, classId, q, limit, offset, ...gatedKey, ...(params.sort ? [params.sort] : [])],
    queryFn: ({ signal }) =>
      guard(() => {
        const qs = new URLSearchParams()
        if (nsKey) qs.set('namespaces', nsKey)
        if (classId) qs.set('class', classId)
        if (q) qs.set('q', q)
        if (params.sort) {
          qs.set('sort', params.sort.key)
          qs.set('dir', params.sort.dir)
        }
        qs.set('limit', String(limit))
        qs.set('offset', String(offset))
        return fetchJSON<GPUWorkloadsResponse>(`/gpus/workloads?${qs}`, signal, base)
      }),
    enabled: gpusEnabled && (options?.enabled ?? true),
    staleTime: 10_000,
    refetchInterval: 30_000,
    placeholderData: (prev, prevQuery) =>
      prevQuery?.queryKey[2] === base &&
      prevQuery?.queryKey[3] === nsKey &&
      prevQuery?.queryKey[4] === classId &&
      prevQuery?.queryKey[5] === q &&
      prevQuery?.queryKey[6] === limit &&
      (prevQuery?.queryKey[7] === offset || !sameSort(prevQuery?.queryKey, params.sort))
        ? prev
        : undefined,
    retry: shouldRetryRadarQuery,
  })
}

export type GPUMeasurementUnit = 'physical_gpu' | 'mig_slice' | 'mig_compute_instance'

export type GPUFleetTelemetryStatus =
  | 'available'
  | 'prometheus_unavailable'
  | 'query_failed'
  | 'access_denied'
  | 'scope_unprovable'
  | 'no_dcgm_series'
  | 'no_series_for_target'

/** Latest fresh readings of devices of one unit; a mean is absent when no device reported. */
export interface GPUReadingSummary {
  devices: number
  computeDevices: number
  computeMeanPercent?: number
  /** Devices whose compute comes from a less preferred DCGM metric, left out of the mean. */
  computeOtherFamilyDevices?: number
  memoryDevices: number
  fbUsedBytes?: number
  fbTotalBytes?: number
}

export interface GPUFleetNodeTelemetry extends GPUReadingSummary {
  node: string
  unit: GPUMeasurementUnit
  migProfile?: string
  sharing: AcceleratorSharingMode
  expectedDevices?: number
}

export interface GPUWorkloadReading extends GPUReadingSummary {
  unit: GPUMeasurementUnit
  provenance: 'uid_verified' | 'pod_label_only'
  otherUnitDevices?: number
}

export interface GPUWorkloadTelemetry {
  /** Joins GPUWorkloadRow.id. */
  id: string
  /** The root's UID, as GPUWorkloadRow.uid. */
  uid?: string
  reading?: GPUWorkloadReading
  sharedPods?: number
  /** Shared GPUs' device readings; only for callers who can list Nodes. */
  sharedDevices?: GPUReadingSummary
  /** Scheduled GPU Pods; those neither reading nor shared have no reading at all. */
  scheduledPods: number
  readingPods: number
  /** Whole NVIDIA GPUs the reading Pods request; absent when unknown. */
  expectedDevices?: number
}

export interface GPUFleetTelemetryResponse {
  status: GPUFleetTelemetryStatus
  reason?: string
  evaluatedAt: number
  nodesWithheld?: boolean
  nodes: GPUFleetNodeTelemetry[]
  workloads: GPUWorkloadTelemetry[]
  selectedNamespaces: string[]
}

// Live Compute and GPU memory for the Devices and Workloads tabs. An older
// Radar has no endpoint: supported is false and the columns stay hidden.
export function useGPUFleetTelemetry(namespaces: string[] = [], options?: { enabled?: boolean; nodesOnly?: boolean }) {
  const gpusEnabled = useGPUsFeatureEnabled()
  const { support, guard, gatedKey } = useRadarFeature('gpuFleetTelemetry')
  const { support: sortSupport } = useRadarFeature('gpuTelemetrySort')
  const base = getApiBase()
  const supported = gpusEnabled && support === 'supported'
  const nsKey = [...namespaces].sort().join(',')
  const view = options?.nodesOnly ? 'nodes' : ''
  const query = useQuery<GPUFleetTelemetryResponse>({
    queryKey: ['gpus', 'telemetry', base, nsKey, view, ...gatedKey],
    queryFn: ({ signal }) =>
      guard(() => {
        const qs = new URLSearchParams()
        if (nsKey) qs.set('namespaces', nsKey)
        if (view) qs.set('view', view)
        const suffix = qs.size > 0 ? `?${qs}` : ''
        return fetchJSON<GPUFleetTelemetryResponse>(`/gpus/telemetry${suffix}`, signal, base)
      }),
    enabled: supported && (options?.enabled ?? true),
    staleTime: 15_000,
    refetchInterval: 30_000,
    placeholderData: (prev, prevQuery) =>
      prevQuery?.queryKey[2] === base && prevQuery?.queryKey[3] === nsKey && prevQuery?.queryKey[4] === view ? prev : undefined,
    retry: shouldRetryRadarQuery,
  })
  return { ...query, supported, sortsLists: supported && sortSupport === 'supported' }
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
  const gpusEnabled = useGPUsFeatureEnabled()
  const { support, guard, gatedKey } = useRadarFeature('gpuTelemetry')
  const base = getApiBase()
  const supported = gpusEnabled && support === 'supported'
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

export function useGPUHistoryTelemetry(
  { kind, namespace, name, range, previousPods }: { kind: string; namespace: string; name: string; range: PrometheusTimeRange; previousPods: boolean },
  enabled: boolean,
) {
  const gpusEnabled = useGPUsFeatureEnabled()
  const { support, guard, gatedKey } = useRadarFeature('gpuHistory')
  const base = getApiBase()
  const path = kind === 'Node'
    ? `/prometheus/gpu/nodes/${encodeURIComponent(name)}`
    : `/prometheus/gpu/workloads/${encodeURIComponent(kind)}/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}`
  const params = new URLSearchParams({ range, ...(previousPods && { previousPods: 'true' }) })
  const supported = gpusEnabled && support === 'supported'
  const query = useQuery<GPUTelemetryResponse>({
    queryKey: ['gpu-history', base, path, previousPods, range, ...gatedKey],
    queryFn: ({ signal }) => guard(() => fetchGPUTelemetry(`${path}?${params}`, signal, base)),
    enabled: enabled && supported,
    staleTime: 30_000,
    refetchInterval: 60_000,
    placeholderData: (prev, prevQuery) => (prevQuery?.queryKey[1] === base && prevQuery?.queryKey[2] === path ? prev : undefined),
    retry: shouldRetryRadarQuery,
  })
  return { ...query, supported }
}

// The efficiency advisory: read whenever the connected Radar advertises the
// route and reports capabilities.gpuAdvisory (current Radars always send true;
// checking both avoids 404s against v1.24.0 clusters where the route was gated).
function useGPUAdvisory(path: string, enabled: boolean) {
  const gpusEnabled = useGPUsFeatureEnabled()
  const { data: capabilities } = useCapabilities()
  const { support, guard, gatedKey } = useRadarFeature('gpuAdvisory')
  const base = getApiBase()
  const on = gpusEnabled && capabilities?.gpuAdvisory === true && support === 'supported'
  const query = useQuery<GPUAdvisoryResponse>({
    queryKey: ['gpu-advisory', base, path, ...gatedKey],
    queryFn: ({ signal }) => guard(() => fetchGPUTelemetry<GPUAdvisoryResponse>(path, signal, base)),
    enabled: enabled && on,
    staleTime: 60_000,
    refetchInterval: 5 * 60_000,
    retry: shouldRetryRadarQuery,
  })
  return { ...query, on }
}

export function useWorkloadGPUAdvisory(kind: string, namespace: string, name: string, enabled: boolean) {
  const path = `/prometheus/gpu/workloads/${encodeURIComponent(kind)}/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}/advisory`
  return useGPUAdvisory(path, enabled && Boolean(kind && namespace && name))
}

export function useNodeGPUAdvisory(name: string | undefined, enabled: boolean) {
  return useGPUAdvisory(`/prometheus/gpu/nodes/${encodeURIComponent(name ?? '')}/advisory`, enabled && Boolean(name))
}

/** Mirrors GPUAdvisoryClassSplit in internal/server/gpus_advisories.go: requested = active + computeQuiet + notJudged. */
export interface GPUAdvisoryClassSplit {
  classId: string
  requested: number
  active: number
  computeQuiet: number
  notJudged: number
  notJudgedByReason: Record<string, number>
  lowerBound: boolean
}

export interface GPUAdvisoryRowGPU extends GPUAdvisoryDevice {
  /** Unix seconds when this GPU's Node was evaluated. */
  evaluatedAt: number
}

export interface GPUAdvisoryRow {
  /** Same IDs as /api/gpus/workloads rows. */
  workloadId: string
  workload: GPUWorkloadRef
  computeQuietGpus: number
  gpus: GPUAdvisoryRowGPU[]
}

/** Mirrors GPUAdvisoryFleetHealth in internal/server/gpus_advisories.go; every figure is withheld from some callers. */
export interface GPUAdvisoryFleetHealth {
  /** Unix seconds. */
  lastRefreshAt?: number
  lastRefreshDurationSeconds?: number
  failedPasses?: number
  nodesWaiting?: number
  nodesFailing?: number
}

/** GET /api/gpus/advisories: the efficiency advisory over every GPU the caller can see. */
export interface GPUAdvisoriesResponse {
  context: string
  /** RFC3339 response construction time. */
  generatedAt: string
  status: 'available' | 'pod_cache_scoped' | 'prometheus_unavailable' | string
  windowSeconds: number
  thresholdPercent: number
  refreshIntervalSeconds: number
  /** How the shared fleet read is keeping up (always present; individual fields may be omitted by caller permissions). */
  fleet: GPUAdvisoryFleetHealth
  computeQuietGpus: number
  lowerBound: boolean
  coverage: {
    judged: number
    total: number | null
    /** Unix seconds of the oldest Node evaluation backing a counted judgment. */
    oldestEvaluatedAt?: number
    /** Count of judged GPUs retained from Nodes whose latest refresh failed or while Prometheus is unreachable. */
    retainedJudged?: number
  }
  classSplit: 'available' | 'needs_node_access' | string
  classes: GPUAdvisoryClassSplit[]
  /** Only with classSplit needs_node_access: why the caller's GPU requests were not judged. */
  notJudgedByReason?: Record<string, number>
  rows: GPUAdvisoryRow[]
  rowsTotal: number
  selectedNamespaces: string[]
  forcedNamespace?: string
}

export function useGPUAdvisoriesOn(): boolean {
  const gpusDisabled = useIsFeatureDisabled('gpus')
  const { data: capabilities } = useCapabilities()
  const { support } = useRadarFeature('gpuAdvisoryFleet')
  return !gpusDisabled && capabilities?.gpuAdvisory === true && support === 'supported'
}

// The fleet advisory: read across every namespace the caller can see, like
// Needs attention and the class ledger.
// current is withheld after a failed refresh, and while the query is
// disabled (React Query keeps its last data): the server expires old
// decisions, and a kept answer would show them past that.
export function useGPUAdvisories(options?: { enabled?: boolean }) {
  const { guard, gatedKey } = useRadarFeature('gpuAdvisoryFleet')
  const base = getApiBase()
  const on = useGPUAdvisoriesOn()
  const enabled = on && (options?.enabled ?? true)
  const query = useQuery<GPUAdvisoriesResponse>({
    queryKey: ['gpus', 'advisories', base, ...gatedKey],
    queryFn: ({ signal }) => guard(() => fetchJSON<GPUAdvisoriesResponse>('/gpus/advisories', signal, base)),
    enabled,
    staleTime: 60_000,
    refetchInterval: 2 * 60_000,
    placeholderData: (prev, prevQuery) => (prevQuery?.queryKey[2] === base ? prev : undefined),
    retry: shouldRetryRadarQuery,
  })
  return { ...query, on, current: enabled && !query.isRefetchError ? query.data : undefined }
}
