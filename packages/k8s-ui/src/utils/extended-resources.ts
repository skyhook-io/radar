// Extended-resource (GPU etc.) helpers shared by table cells, renderers, and
// the GPU views. Keep all effective-request math here — K8s semantics for
// extended resources are subtle and must not be reimplemented per call site.

import { parseQuantityToNumber } from './format'

const STANDARD_NODE_RESOURCES = new Set(['cpu', 'memory', 'pods', 'ephemeral-storage'])

// Fractional / virtualized GPU keys (HAMi, Volcano vGPU, NVIDIA vGPU).
// Classified as GPU accelerators for display and sharing badges, while excluded
// from isGpuCountKey so fractional values never distort physical device counts.
export function isVgpuResourceKey(key: string): boolean {
  return (
    key.startsWith('nvidia.com/gpumem') ||
    key.startsWith('nvidia.com/gpucores') ||
    key.startsWith('volcano.sh/vgpu') ||
    key.startsWith('hami.io/')
  )
}

// Broad GPU detection for badging/labeling: whole-GPU keys (nvidia.com/gpu,
// amd.com/gpu, renamed nvidia.com/gpu.shared, nvidia.com/vgpu), NVIDIA MIG
// slices (including .shared), Intel's gpu.intel.com family
// (i915/xe/millicores/memory.max/tiles), and fractional/vGPU sharing keys
// (HAMi, Volcano vGPU, nvidia.com/gpumem*).
export function isGpuResourceKey(key: string): boolean {
  return (
    key.endsWith('/gpu') ||
    key.endsWith('/gpu.shared') ||
    key === 'nvidia.com/vgpu' ||
    key.startsWith('nvidia.com/mig-') ||
    key.startsWith('gpu.intel.com/') ||
    isVgpuResourceKey(key)
  )
}

// Accelerator keys include GPUs plus non-GPU ML/compute accelerators
// (AWS Neuron, Google TPU, Intel Gaudi).
export function isAcceleratorResourceKey(key: string): boolean {
  return (
    isGpuResourceKey(key) ||
    key.startsWith('aws.amazon.com/neuron') ||
    key === 'google.com/tpu' ||
    key.startsWith('google.com/tpu-') ||
    key.startsWith('habana.ai/')
  )
}

// Non-GPU accelerators keep their own unit label so they are never collapsed
// into "GPU".
export function getAcceleratorKindLabel(key: string): string | undefined {
  if (key.startsWith('aws.amazon.com/neuron')) return 'Neuron accelerator · not a GPU'
  if (key === 'google.com/tpu' || key.startsWith('google.com/tpu-')) return 'TPU accelerator · not a GPU'
  if (key.startsWith('habana.ai/')) return 'Gaudi accelerator · not a GPU'
  return undefined
}

// Detects device-sharing evidence (NVIDIA time-slicing, MPS, renamed .shared
// resources, or HAMi / vGPU fractional keys and node annotations). Returns
// undefined when no sharing evidence exists.
export function getAcceleratorSharingLabel(
  key: string,
  nodeLabels?: Record<string, string>,
  nodeAnnotations?: Record<string, string>,
): string | undefined {
  if (isVgpuResourceKey(key)) {
    return 'Shared vGPU'
  }
  if (key === 'nvidia.com/gpu' && nodeAnnotations?.['hami.io/node-nvidia-register']) {
    return 'Shared vGPU (HAMi)'
  }
  const isRenamedShared = key.endsWith('/gpu.shared') || (key.startsWith('nvidia.com/mig-') && key.endsWith('.shared'))
  const baseKey = isRenamedShared ? key.slice(0, -'.shared'.length) : key
  const isNvidiaGpuOrMig = baseKey === 'nvidia.com/gpu' || baseKey.startsWith('nvidia.com/mig-')
  if (isNvidiaGpuOrMig && nodeLabels) {
    const strategy = nodeLabels[`${baseKey}.sharing-strategy`]
    const replicas = Number(nodeLabels[`${baseKey}.replicas`])
    const hasReplicas = Number.isFinite(replicas) && replicas > 1
    if (strategy === 'time-slicing') {
      return hasReplicas ? `Time-sliced (${replicas}×)` : 'Time-sliced'
    }
    if (strategy === 'mps') {
      return hasReplicas ? `MPS shared (${replicas}×)` : 'MPS shared'
    }
    if (hasReplicas) {
      return `Shared (${replicas}×)`
    }
  }
  if (isRenamedShared) {
    return 'Shared'
  }
  return undefined
}

// Whole-GPU / MIG / Intel GPU device-count keys used by scalar Pod and Node
// GPU columns. Excludes fractional dimensions (gpu.intel.com/millicores,
// memory.max, tiles; nvidia.com/gpumem, gpucores) AND shared/vGPU keys
// (*/gpu.shared, nvidia.com/vgpu) so scalar GPU columns never sum virtual
// shares or vGPUs into whole-GPU device totals.
export function isGpuCountKey(key: string): boolean {
  return (
    key.endsWith('/gpu') ||
    key.startsWith('nvidia.com/mig-') ||
    key === 'gpu.intel.com/i915' ||
    key === 'gpu.intel.com/xe'
  )
}

// GPU presence keys for cluster-level detection (e.g. CapacityCard) where
// shared/vGPU keys also indicate GPU hardware without summing into whole GPUs.
export function isGpuPresenceKey(key: string): boolean {
  return isGpuCountKey(key) || key === 'nvidia.com/gpu.shared' || key === 'nvidia.com/vgpu'
}

const OTHER_ACCELERATOR_KEYS = new Set([
  'aws.amazon.com/neuron',
  'aws.amazon.com/neurondevice',
  'aws.amazon.com/neuroncore',
  'google.com/tpu',
  'habana.ai/gaudi',
])

export function isOtherAcceleratorKey(key: string): boolean {
  return OTHER_ACCELERATOR_KEYS.has(key)
}

export function isAcceleratorCountKey(key: string): boolean {
  return isGpuPresenceKey(key) || isOtherAcceleratorKey(key)
}

export interface AcceleratorResourceEntry {
  key: string
  count: number
  isGpu: boolean
}

export function getAcceleratorResourceSummary(
  resources: Record<string, string | number> | undefined,
): AcceleratorResourceEntry[] {
  if (!resources) return []
  const out: AcceleratorResourceEntry[] = []
  for (const [key, raw] of Object.entries(resources)) {
    if (!isAcceleratorCountKey(key)) continue
    const count = asCount(raw)
    if (count > 0) {
      out.push({ key, count, isGpu: isGpuPresenceKey(key) })
    }
  }
  out.sort((a, b) => {
    if (a.isGpu !== b.isGpu) return a.isGpu ? -1 : 1
    if (a.count !== b.count) return b.count - a.count
    return a.key.localeCompare(b.key)
  })
  return out
}

// GPUs are canonically specified in limits only: the request defaults to the
// limit, and the two must be equal when both are set (no overcommit).
export function getEffectiveResourceValue(resources: any, key: string): string | undefined {
  return resources?.requests?.[key] ?? resources?.limits?.[key]
}

// Merged per-key effective view of a container resources block. Needed for pod
// TEMPLATES (workload detail): apiserver defaulting copies limits→requests only
// on live Pods, never on templates, so limits-only GPU templates have no requests.
export function getEffectiveResources(resources: any): Record<string, string> {
  const keys = new Set([
    ...Object.keys(resources?.requests || {}),
    ...Object.keys(resources?.limits || {}),
  ])
  const out: Record<string, string> = {}
  for (const key of keys) {
    const value = getEffectiveResourceValue(resources, key)
    if (value !== undefined) out[key] = value
  }
  return out
}

// K8s quantity → number. Counts are usually plain integers, but quantities may
// legally carry suffixes: "3000m" is 3, "3k" is 3000. The shared quantity
// parser is the one place that knows the suffix table.
function asCount(value: unknown): number {
  if (typeof value === 'number') return Number.isFinite(value) ? value : 0
  return parseQuantityToNumber(String(value ?? ''))
}

function containerGpuCount(container: any): number {
  const resources = container?.resources
  const keys = new Set([
    ...Object.keys(resources?.requests || {}),
    ...Object.keys(resources?.limits || {}),
  ])
  let total = 0
  for (const key of keys) {
    if (isGpuCountKey(key)) total += asCount(getEffectiveResourceValue(resources, key))
  }
  return total
}

// Effective pod GPU count per scheduling semantics:
// max(sum of regular containers, largest init container).
export function getPodGpuCount(pod: any): number {
  const containers: any[] = pod?.spec?.containers || []
  const initContainers: any[] = pod?.spec?.initContainers || []
  const regular = containers.reduce((sum, c) => sum + containerGpuCount(c), 0)
  const init = initContainers.reduce((max, c) => Math.max(max, containerGpuCount(c)), 0)
  return Math.max(regular, init)
}

export function getNodeGpuCount(node: any): number {
  const allocatable = node?.status?.allocatable || {}
  let total = 0
  for (const [key, value] of Object.entries(allocatable)) {
    if (isGpuCountKey(key)) total += asCount(value)
  }
  return total
}

export interface ExtendedCapacityRow {
  key: string
  capacity?: string
  allocatable?: string
  isGpu: boolean
  isAccelerator: boolean
}

// Node capacity/allocatable keys beyond the curated cpu/memory/pods/ephemeral-storage
// rows (hugepages, attachable-volumes, vendor GPU/accelerator keys, ...).
// GPUs sort first, then other accelerators, then remaining extended keys.
// All-zero rows are dropped — every node advertises hugepages-* as "0".
export function getExtendedCapacityRows(capacity: any, allocatable: any): ExtendedCapacityRow[] {
  const keys = new Set([...Object.keys(capacity || {}), ...Object.keys(allocatable || {})])
  const rows: ExtendedCapacityRow[] = []
  for (const key of keys) {
    if (STANDARD_NODE_RESOURCES.has(key)) continue
    if ((capacity?.[key] ?? '0') === '0' && (allocatable?.[key] ?? '0') === '0') continue
    rows.push({
      key,
      capacity: capacity?.[key],
      allocatable: allocatable?.[key],
      isGpu: isGpuResourceKey(key),
      isAccelerator: isAcceleratorResourceKey(key),
    })
  }
  rows.sort((a, b) => {
    if (a.isGpu !== b.isGpu) return a.isGpu ? -1 : 1
    if (a.isAccelerator !== b.isAccelerator) return a.isAccelerator ? -1 : 1
    return a.key.localeCompare(b.key)
  })
  return rows
}

// Whether a Node advertises any accelerator resource (GPU, MIG, vGPU, Neuron,
// TPU, Gaudi), excluding non-accelerator extended keys like attachable-volumes-*
// or hugepages-*.
export function hasAcceleratorCapacity(capacity: any, allocatable: any): boolean {
  return getExtendedCapacityRows(capacity, allocatable).some((row) => row.isAccelerator)
}

// Mirrors nodeHasGPUSignals in internal/prometheus/gpu.go, the GPU telemetry
// engine's rule for a GPU node, so the page asks exactly when the engine
// treats the node as one.
export function isDcgmGpuKey(key: string): boolean {
  return key === 'nvidia.com/gpu' || key === 'nvidia.com/gpu.shared' || key.startsWith('nvidia.com/mig-') ||
    key === 'nvidia.com/gpumem' || key === 'nvidia.com/gpucores' || key === 'nvidia.com/vgpu'
}

export function nodeHasDcgmGpuSignals(node: any): boolean {
  if (Object.entries(node?.status?.capacity || {}).some(([key, value]) => isDcgmGpuKey(key) && asCount(value) !== 0)) return true
  return Object.keys(node?.metadata?.labels || {}).some((key) =>
    key.startsWith('nvidia.com/gpu.') || key.startsWith('nvidia.com/mig.') || key.startsWith('hami.io/'))
}

const BUILTIN_WORKLOAD_GROUPS: Record<string, string> = {
  Pod: '', Deployment: 'apps', StatefulSet: 'apps', DaemonSet: 'apps', ReplicaSet: 'apps', Job: 'batch', CronJob: 'batch',
}

// Whether a Pod or a workload's Pod template asks for a GPU DCGM Exporter
// can measure, fractional and shared keys included. The telemetry route reads
// only built-in kinds, so a CRD reusing one of their Kind names never qualifies.
export function workloadRequestsDcgmGpu(resource: any): boolean {
  const group = BUILTIN_WORKLOAD_GROUPS[resource?.kind]
  if (group === undefined) return false
  const apiVersion = resource?.apiVersion
  if (typeof apiVersion === 'string' && (apiVersion.includes('/') ? apiVersion.slice(0, apiVersion.lastIndexOf('/')) : '') !== group) return false
  const spec = resource?.kind === 'Pod'
    ? resource.spec
    : resource?.kind === 'CronJob'
      ? resource.spec?.jobTemplate?.spec?.template?.spec
      : resource?.spec?.template?.spec
  const containers: any[] = [...(spec?.containers || []), ...(spec?.initContainers || [])]
  return containers.some((c) => Object.entries(getEffectiveResources(c?.resources)).some(([key, value]) => isDcgmGpuKey(key) && asCount(value) > 0))
}
