import { useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import type { Certainty } from '@skyhook-io/k8s-ui'
import type { GPUAdvisoryDevice, GPUAdvisoryResponse, GPUTelemetryResponse } from '@skyhook-io/k8s-ui/types/gpu-telemetry'
import type { WorkspaceKindCoverage } from '../components/workspace/coverage'
import { getApiBase } from './config'
import { ApiError, fetchJSON, useCapabilities, useRadarFeature } from './client'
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
}

export interface GPUDeviceRow {
  id: string
  nodeName: string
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
  /** The root's UID; absent from an older Radar. */
  uid?: string
  kueueWorkload?: string
  /** Absent from an older Radar. */
  kueueWorkloadUid?: string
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
}

export function useGPUSidebarDiscovery(options?: { enabled?: boolean }) {
  const gpusDisabled = useIsFeatureDisabled('gpus')
  const { guard, gatedKey } = useRadarFeature('gpuWorkspace')
  const base = getApiBase()
  return useQuery<GPUWorkspaceSidebarResponse>({
    queryKey: ['gpus', 'sidebar', base, ...gatedKey],
    queryFn: ({ signal }) =>
      guard(() => fetchJSON<GPUWorkspaceSidebarResponse>('/gpus/workspace?view=sidebar', signal, base)),
    enabled: !gpusDisabled && (options?.enabled ?? true),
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
  const gpusDisabled = useIsFeatureDisabled('gpus')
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
    enabled: !gpusDisabled && (options?.enabled ?? true),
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
  const gpusDisabled = useIsFeatureDisabled('gpus')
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
    enabled: !gpusDisabled && (options?.enabled ?? true),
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
  const gpusDisabled = useIsFeatureDisabled('gpus')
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
    enabled: !gpusDisabled && (options?.enabled ?? true),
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

/** Mirrors pkg/opencost IdleGPURate: on firing GPUs from a Radar that advertises gpuIdleCost. */
export interface GPUIdleRate {
  /** Per GPU, never divided by the node's GPU count; null when withheld. */
  idleGpuHourlyRate: number | null
  idleGpuHourlyRateWithheld?: string
  basis: string
  currency: string
}

export interface GPUAdvisoryRowGPU extends GPUAdvisoryDevice, Partial<GPUIdleRate> {
  evaluatedAt: number
}

/** Mirrors IdleGPUs in internal/server/gpus_advisories.go; MCP get_cost with include_idle_gpu carries the same block. */
export interface GPUIdleGPUs {
  quietGpus: number
  pricedGpus: number
  /** Covers pricedGpus of quietGpus only; null when none is priced. */
  pricedHourlySubtotal: number | null
  currency: string
  withheldByReason: Record<string, number>
  basis: string
  coverage: { status: string; lowerBound: boolean; judged: number; total: number | null; oldestEvaluatedAt?: number }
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
  lastRefreshSeconds?: number
  failedPasses?: number
  nodesWaiting?: number
  nodesFailing?: number
}

/** GET /api/gpus/advisories: the efficiency advisory over every GPU the caller can see. */
export interface GPUAdvisoriesResponse {
  context: string
  generatedAt: string
  status: 'available' | 'pod_cache_scoped' | 'prometheus_unavailable' | string
  mode: 'on' | 'validation' | string
  windowSeconds: number
  thresholdPercent: number
  refreshIntervalSeconds: number
  /** How the shared fleet read is keeping up; absent from older Radars. */
  fleet?: GPUAdvisoryFleetHealth
  computeQuietGpus: number
  lowerBound: boolean
  coverage: { judged: number; total: number | null; oldestEvaluatedAt?: number }
  classSplit: 'available' | 'needs_node_access' | string
  classes: GPUAdvisoryClassSplit[]
  /** Only with classSplit needs_node_access: why the caller's GPU requests were not judged. */
  notJudgedByReason?: Record<string, number>
  rows: GPUAdvisoryRow[]
  rowsTotal: number
  selectedNamespaces: string[]
  forcedNamespace?: string
  /** Joined from GET /api/opencost/gpu-idle-prices; never sent by the advisory route. */
  idleGpus?: GPUIdleGPUs
}

/** Mirrors GPUIdlePricesResponse: rows list firing GPUs only. */
export interface GPUIdlePricesResponse {
  idleGpus: GPUIdleGPUs
  rows: { workloadId: string; gpus: ({ node: string; gpu?: string; uuid?: string } & GPUIdleRate)[] }[]
}

function idleRateKey(workloadId: string, g: { node: string; gpu?: string; uuid?: string }): string {
  return [workloadId, g.node, g.gpu ?? '', g.uuid ?? ''].join('|')
}

/** The advisory with each firing GPU's rate and the idleGpus block joined in. */
export function withIdlePrices(advisory: GPUAdvisoriesResponse, prices: GPUIdlePricesResponse): GPUAdvisoriesResponse {
  const rates = new Map<string, GPUIdleRate>()
  for (const row of prices.rows) {
    for (const { node, gpu, uuid, ...rate } of row.gpus) rates.set(idleRateKey(row.workloadId, { node, gpu, uuid }), rate)
  }
  return {
    ...advisory,
    idleGpus: prices.idleGpus,
    rows: advisory.rows.map((row) => ({
      ...row,
      gpus: row.gpus.map((g) => {
        const rate = g.fire ? rates.get(idleRateKey(row.workloadId, g)) : undefined
        return rate ? { ...g, ...rate } : g
      }),
    })),
  }
}

export function useGPUAdvisoriesOn(): boolean {
  const gpusDisabled = useIsFeatureDisabled('gpus')
  const { data: capabilities } = useCapabilities()
  const { support } = useRadarFeature('gpuAdvisoryFleet')
  return !gpusDisabled && capabilities?.gpuAdvisory === true && support === 'supported'
}

// The fleet advisory: read only while this Radar's operator turned the
// advisory on and the Radar serves the fleet route. It is read across every
// namespace the caller can see, like Needs attention and the class ledger.
// current is withheld after a failed refresh, and while the query is
// disabled (React Query keeps its last data): the server expires old
// decisions, and a kept answer would show them past that.
// prices joins the compute-quiet GPUs' prices from the cost route, read only
// while Cost is not disabled for this user.
export function useGPUAdvisories(options?: { enabled?: boolean; prices?: boolean }) {
  const { support, guard, gatedKey } = useRadarFeature('gpuAdvisoryFleet')
  const costDisabled = useIsFeatureDisabled('cost')
  const idleCost = useRadarFeature('gpuIdleCost')
  // Whether this Radar prices compute-quiet GPUs at all, so a missing price
  // reads "needs a newer Radar" rather than withheld.
  const pricesSupported = idleCost.support === 'supported'
  const pricing = (options?.prices ?? false) && !costDisabled && pricesSupported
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
  const pricesQuery = useQuery<GPUIdlePricesResponse>({
    queryKey: ['opencost', 'gpu-idle-prices', base, ...idleCost.gatedKey],
    queryFn: ({ signal }) => idleCost.guard(() => fetchJSON<GPUIdlePricesResponse>('/opencost/gpu-idle-prices', signal, base)),
    enabled: enabled && pricing,
    staleTime: 60_000,
    refetchInterval: 2 * 60_000,
    retry: shouldRetryRadarQuery,
  })
  const advisory = enabled && !query.isRefetchError ? query.data : undefined
  const prices = pricing && !pricesQuery.isError ? pricesQuery.data : undefined
  const current = useMemo(() => (advisory && prices ? withIdlePrices(advisory, prices) : advisory), [advisory, prices])
  return {
    ...query,
    on,
    supported: support === 'supported',
    pricesSupported,
    pricing,
    pricesFailed: pricing && pricesQuery.isError,
    current,
  }
}
