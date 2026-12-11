import type { ReactNode } from 'react'
import { Badge } from '../ui/Badge'
import { Tooltip } from '../ui/Tooltip'
import { ClusterScopeNote } from '../ui/ClusterScopeNote'
import { isClusterScopeWithheld } from '../../types/cluster-scope'
import { formatMemoryBytes } from '../../utils/format'
import { useNow } from '../../hooks/useNow'
import type { GPUAdvisoryDevice, GPUAdvisoryResponse, GPUDeviceTelemetry, GPUPodRef, GPUTelemetryResponse } from '../../types/gpu-telemetry'

export interface GPUTelemetryInput {
  data?: GPUTelemetryResponse
  loading?: boolean
  error?: string
  /** Shown above the last good answer when a later refresh failed. */
  refreshNotice?: ReactNode
  /** When the answer arrived (ms since epoch), so readings keep ageing while no new answer comes. */
  updatedAt?: number
}

// The engine's fresh limit (gpuMaxFreshSampleAge).
const MAX_FRESH_SAMPLE_AGE_SECONDS = 300

export const STATE_TITLES: Record<string, string> = {
  prometheus_unavailable: 'GPU activity not connected',
  query_failed: 'GPU activity unavailable',
  access_denied: 'GPU activity not permitted',
  scope_unprovable: 'GPU activity withheld for this cluster',
  no_dcgm_series: 'GPU activity not found: no DCGM Exporter metrics',
  no_gpu_requested: 'No GPU requested',
}

// Same words as the Node Accelerators card (getAcceleratorSharingLabel in
// utils/extended-resources.ts).
const SHARING_LABELS: Record<string, string> = {
  exclusive: 'Exclusive',
  mig: 'MIG',
  time_sliced: 'Time-sliced',
  mps: 'MPS shared',
  hami: 'Shared vGPU (HAMi)',
  dra: 'DRA',
}

const PROVENANCE: Record<string, { label: string; title: string }> = {
  uid_verified: { label: 'UID verified', title: "The series' Pod UID matches the live Pod." },
  pod_label_only: { label: 'Name matched', title: 'Matched by Pod name and namespace; the Pod UID was not verified.' },
  device_only: { label: 'Device only', title: 'The reading is not attributed to a Pod.' },
}

function gpuSharingLabel(device: Pick<GPUDeviceTelemetry, 'sharing' | 'migProfile'>): string {
  const label = SHARING_LABELS[device.sharing] ?? 'Sharing unknown'
  return device.sharing === 'mig' && device.migProfile ? `MIG ${device.migProfile}` : label
}

// DCGM's graphics-engine activity is the profiling metric; GPU_UTIL is the
// coarser "any kernel running" fallback, so the label says which one this is.
function gpuComputeMetricLabel(family: string | undefined): string {
  if (family === 'gr_engine_util_ratio' || family === 'gr_engine_active') return 'graphics engine active'
  if (family === 'dev_gpu_util_ratio' || family === 'dev_gpu_util') return 'GPU utilization'
  return 'compute'
}

function formatAgeSeconds(seconds: number): string {
  const s = Math.max(0, Math.floor(seconds))
  if (s < 60) return `${s}s`
  if (s < 3600) return `${Math.floor(s / 60)}m`
  if (s < 86400) return `${Math.floor(s / 3600)}h`
  return `${Math.floor(s / 86400)}d`
}

function deviceName(device: GPUDeviceTelemetry): string {
  const index = device.gpu ? `GPU ${device.gpu}` : device.device || device.uuid || 'GPU'
  const mig = device.migInstanceId ? ` · slice ${device.migInstanceId}${device.migComputeInstanceId ? `/${device.migComputeInstanceId}` : ''}` : ''
  return index + mig
}

function deviceKey(device: GPUDeviceTelemetry): string {
  return [device.node, device.uuid ?? device.gpu ?? device.device, device.migInstanceId, device.migComputeInstanceId].join('/')
}

// sampleAgeSeconds and fresh describe the answer when the server evaluated
// it; add the time since it arrived so a paused poll cannot keep a reading fresh.
function useAgedDevices(input: GPUTelemetryInput): GPUDeviceTelemetry[] {
  const devices = input.data?.status === 'available' ? input.data.devices : []
  const now = useNow(devices.length > 0 && input.updatedAt != null, 15_000)
  const elapsed = input.updatedAt ? Math.max(0, (now - input.updatedAt) / 1000) : 0
  return devices.map((device) => {
    const sampleAgeSeconds = device.sampleAgeSeconds + elapsed
    return { ...device, sampleAgeSeconds, fresh: device.fresh && sampleAgeSeconds <= MAX_FRESH_SAMPLE_AGE_SECONDS }
  })
}

function podLabel(pod: GPUPodRef): string {
  return `${pod.namespace}/${pod.name}`
}

function Notice({ title, children }: { title: string; children?: ReactNode }) {
  return (
    <div role="note" className="rounded-lg border border-theme-border bg-theme-surface px-3 py-2 text-xs text-theme-text-secondary">
      <p className="font-medium text-theme-text-primary">{title}</p>
      {children && <p className="mt-0.5 break-words">{children}</p>}
    </div>
  )
}

function StateNotice({ input, emptyTitle }: { input: GPUTelemetryInput; emptyTitle: string }) {
  if (input.loading && !input.data) return <p role="status" className="text-xs text-theme-text-tertiary">Loading GPU activity…</p>
  if (!input.data) return <Notice title="GPU activity unavailable">{input.error}</Notice>
  const { status, reason, clusterScope } = input.data
  if (status === 'scope_unprovable' && isClusterScopeWithheld(clusterScope)) {
    return <ClusterScopeNote scope={clusterScope} title={STATE_TITLES.scope_unprovable} />
  }
  if (status === 'no_series_for_target') return <Notice title={emptyTitle}>{reason}</Notice>
  return <Notice title={STATE_TITLES[status] ?? 'GPU activity state unknown'}>{reason}</Notice>
}

function ComputeValue({ device }: { device: GPUDeviceTelemetry }) {
  if (device.computePercent == null) {
    return <Tooltip content="No compute reading was reported"><span className="text-theme-text-tertiary">not reported</span></Tooltip>
  }
  return (
    <span className={device.fresh ? 'text-theme-text-primary' : 'text-theme-text-tertiary'}>
      {Math.round(device.computePercent)}%
      <span className="ml-1 text-[11px] font-normal text-theme-text-tertiary">{gpuComputeMetricLabel(device.computeMetricFamily)}</span>
    </span>
  )
}

function MemoryValue({ device }: { device: GPUDeviceTelemetry }) {
  if (device.fbUsedBytes == null) return <span className="text-theme-text-tertiary">not reported</span>
  return (
    <span className={device.fresh ? 'text-theme-text-primary' : 'text-theme-text-tertiary'}>
      {formatMemoryBytes(device.fbUsedBytes)}
      {device.fbTotalBytes != null && <span className="text-theme-text-tertiary"> / {formatMemoryBytes(device.fbTotalBytes)}</span>}
    </span>
  )
}

function Freshness({ device }: { device: GPUDeviceTelemetry }) {
  if (device.fresh) return null
  return (
    <Tooltip content="The newest reading is older than five minutes.">
      <Badge severity="warning" size="sm">
        stale · {formatAgeSeconds(device.sampleAgeSeconds)} ago
      </Badge>
    </Tooltip>
  )
}

function Readings({ device, scopeLabel }: { device: GPUDeviceTelemetry; scopeLabel?: string }) {
  return (
    <div className="mt-1.5 grid grid-cols-2 gap-2 text-xs">
      <div className="min-w-0">
        <div className="text-[11px] text-theme-text-tertiary">Compute{scopeLabel}</div>
        <div className="font-semibold tabular-nums"><ComputeValue device={device} /></div>
      </div>
      <div className="min-w-0">
        <div className="text-[11px] text-theme-text-tertiary">VRAM{scopeLabel}</div>
        <div className="font-semibold tabular-nums"><MemoryValue device={device} /></div>
      </div>
    </div>
  )
}

function ProvenanceBadge({ provenance }: { provenance: string }) {
  const p = PROVENANCE[provenance]
  return p ? <Tooltip content={p.title}><Badge tone="note" size="sm">{p.label}</Badge></Tooltip> : null
}

function Attribution({ device }: { device: GPUDeviceTelemetry }) {
  let who: ReactNode
  if (device.pod) {
    who = <span className="font-mono text-theme-text-primary">{podLabel(device.pod)}</span>
  } else if (device.podAccessWithheld) {
    who = 'Pod hidden: its namespace is outside your access or Radar\'s view'
  } else if (device.attributionMismatch) {
    who = "Not attributed: the series' Pod UID does not match the live Pod"
  } else if (device.readingScope === 'device' && device.sharing !== 'exclusive' && (device.coResidentPods?.length || device.coResidentWithheld)) {
    const pods = device.coResidentPods ?? []
    const hidden = device.coResidentWithheld ?? 0
    // Unknown sharing reads device-wide without proof that anything shares it.
    const lead = device.sharing === 'unknown' ? 'Pods on this GPU:' : 'Shared by'
    who = pods.length === 0 ? `${lead} ${hidden} hidden ${hidden === 1 ? 'Pod' : 'Pods'}` : (
      <>
        {lead} <span className="font-mono text-theme-text-primary">{pods.map(podLabel).join(', ')}</span>
        {device.coResidentWithheld ? ` +${device.coResidentWithheld} hidden` : ''}
      </>
    )
  } else {
    who = 'No Pod attributed'
  }
  return (
    <div className="mt-1 flex flex-wrap items-center gap-1.5 text-xs text-theme-text-secondary">
      <span className="min-w-0 break-all">{who}</span>
      <ProvenanceBadge provenance={device.provenance} />
    </div>
  )
}

// A Pod-attributed reading is only known to be that Pod's own when the device
// was confirmed unshared (exclusive, or a MIG slice of its own).
function UnconfirmedSharing({ device }: { device: GPUDeviceTelemetry }) {
  if (device.readingScope !== 'pod' || device.sharing === 'exclusive' || device.sharing === 'mig') return null
  return (
    <p className="mt-1 text-xs text-theme-text-secondary">
      Radar could not confirm this GPU is unshared, so the reading may include other Pods' work.
    </p>
  )
}

// On an available answer, reason says which readings were left out.
function PartialNote({ reason }: { reason?: string }) {
  return reason ? <p className="text-xs text-theme-text-secondary">{reason}</p> : null
}

function SourceLine() {
  return (
    <p className="text-[11px] text-theme-text-tertiary">
      Measured by DCGM Exporter through Prometheus. Separate from the GPUs Kubernetes has allocated.
    </p>
  )
}

/** What a firing GPU's link opens: the Pod's workload, or the Pod itself. */
export interface GPUAdvisoryTarget {
  kind: string
  group?: string
  namespace: string
  name: string
}

export interface NodeGPUAdvisoryInput {
  data?: GPUAdvisoryResponse
  /** Shown when a later advisory refresh failed and data is the last good answer. */
  refreshNotice?: ReactNode
  /** Also say why each GPU did not fire (the operator's validation mode). */
  showReasons?: boolean
  onOpenTarget?: (target: GPUAdvisoryTarget) => void
}

// The advisory refreshes less often than readings, so a decision about a Pod
// that has since left the GPU must not label the Pod that took it.
function samePod(a: GPUPodRef | undefined, b: GPUPodRef | undefined): boolean {
  if (!a) return true
  return Boolean(b) && a.namespace === b?.namespace && a.name === b.name && (!a.uid || !b.uid || a.uid === b.uid)
}

function sameDevice(d: GPUAdvisoryDevice, device: GPUDeviceTelemetry): boolean {
  return d.node === device.node && (d.uuid ? d.uuid === device.uuid : d.gpu === device.gpu) &&
    d.migInstanceId === device.migInstanceId && d.migComputeInstanceId === device.migComputeInstanceId && samePod(d.pod, device.pod)
}

function advisoryFor(device: GPUDeviceTelemetry, advisory: NodeGPUAdvisoryInput | undefined): GPUAdvisoryDevice | undefined {
  if (advisory?.data?.status !== 'available') return undefined
  return advisory.data.devices.find((d) => sameDevice(d, device))
}

function NodeDeviceAdvisory({ device, advisory, input }: { device: GPUAdvisoryDevice; advisory: GPUAdvisoryResponse; input: NodeGPUAdvisoryInput }) {
  const window = `${Math.round(advisory.windowSeconds / 3600)}h`
  if (!device.fire) {
    if (!input.showReasons) return null
    return <p className="mt-1 text-xs text-theme-text-secondary">No advisory: {advisoryReasonText(device.reason, device, window, advisory.thresholdPercent)}</p>
  }
  const pod = device.pod
  const target: GPUAdvisoryTarget | undefined = pod && (device.workload
    ? { kind: device.workload.kind, group: device.workload.group, namespace: pod.namespace, name: device.workload.name }
    : { kind: 'Pod', namespace: pod.namespace, name: pod.name })
  return (
    <p className="mt-1 text-xs text-theme-text-secondary">
      Compute-quiet: GPU compute under {advisory.thresholdPercent}% for {window}.
      {target && input.onOpenTarget && (
        <>
          {' '}
          <button type="button" className="text-accent-text hover:underline" onClick={() => input.onOpenTarget?.(target)}>
            Open {target.kind} {target.name}
          </button>
        </>
      )}
    </p>
  )
}

/** Node detail: one row per observed GPU or MIG slice. */
export function NodeGPUTelemetryStrip({ input, advisory }: { input: GPUTelemetryInput; advisory?: NodeGPUAdvisoryInput }) {
  const data = input.data
  const devices = useAgedDevices(input)
  if (data?.status !== 'available') {
    return (
      <div className="space-y-2">
        {input.refreshNotice}
        <StateNotice input={input} emptyTitle="No GPU activity readings for this node" />
        <SourceLine />
      </div>
    )
  }
  const advisoryData = advisory?.data?.status === 'available' ? advisory.data : undefined
  return (
    <div className="space-y-2">
      {input.refreshNotice}
      {advisory?.refreshNotice}
      <PartialNote reason={data.reason} />
      {advisoryData?.devices.some((d) => d.reason === 'no_pod_uid' && d.pod) && <PodUIDSetupHint />}
      {devices.map((device) => {
        const decision = advisoryFor(device, advisory)
        return (
          <div key={deviceKey(device)} className="card-inner" data-gpu-device={device.gpu} data-advisory={decision ? (decision.fire ? 'fire' : decision.reason) : undefined}>
            <div className="flex flex-wrap items-center gap-1.5 text-xs">
              <span className="font-semibold text-theme-text-primary">{deviceName(device)}</span>
              {device.modelName && <span className="text-theme-text-tertiary">{device.modelName}</span>}
              <Badge tone="structural" size="sm">{gpuSharingLabel(device)}</Badge>
              <Freshness device={device} />
              {decision?.fire && advisoryData && (
                <Tooltip content={`GPU compute under ${advisoryData.thresholdPercent}% for the last ${Math.round(advisoryData.windowSeconds / 3600)}h`}>
                  <Badge severity="info" size="sm">compute-quiet {Math.round(advisoryData.windowSeconds / 3600)}h</Badge>
                </Tooltip>
              )}
            </div>
            <Attribution device={device} />
            <UnconfirmedSharing device={device} />
            {decision && advisoryData && advisory && <NodeDeviceAdvisory device={decision} advisory={advisoryData} input={advisory} />}
            <Readings device={device} />
          </div>
        )
      })}
      <SourceLine />
    </div>
  )
}

export interface GPUAdvisoryInput {
  data?: GPUAdvisoryResponse
  /** Shown when a later advisory refresh failed and data is the last good answer. */
  refreshNotice?: ReactNode
  /** data is the last good answer after a failed refresh: no scale pointer. */
  stale?: boolean
  /** The workload's kind, named by the scale pointer when the advisory carries one. */
  scaleKind?: string
  /** Opens the tab where the workload's scale action lives; omit when the caller cannot scale it. */
  onOpenScale?: () => void
  /** Also say why each GPU did not fire (the operator's validation mode). */
  showReasons?: boolean
}

const SHARING_REASONS = new Set(['mig', 'time_sliced', 'mps', 'hami', 'dra'])

function advisoryReasonText(reason: string | undefined, device: GPUAdvisoryDevice, window: string, threshold: number): string {
  if (reason && SHARING_REASONS.has(reason)) {
    return `This GPU is shared or partitioned: ${SHARING_LABELS[reason]}. One Pod's use cannot be judged.`
  }
  switch (reason) {
    case 'activity_above_threshold': return `GPU compute (${gpuComputeMetricLabel(device.computeMetricFamily)}) was at or above ${threshold}% in the last ${window}.`
    case 'serving': return 'Inference servers wait for requests while holding a GPU, so Radar does not judge them.'
    case 'stale': return 'The newest reading is older than five minutes.'
    case 'window_incomplete': return `Radar does not have ${window} of readings for this Pod on this GPU yet.`
    case 'sample_gap': return `Readings stopped for more than ten minutes in the last ${window}.`
    case 'sharing_unknown': return 'Radar could not confirm this GPU is unshared.'
    case 'sharing_changed': return `How this GPU is shared changed in the last ${window}.`
    case 'pod_label_only': return 'Readings are matched to this Pod by name only, not by its UID.'
    case 'device_only': return device.pod ? 'Readings are not attributed to this Pod.' : 'Readings are not attributed to any Pod.'
    case 'device_unknown': return 'Readings do not name the physical GPU, so Radar cannot tell they all come from one device.'
    case 'pod_recreated': return `The Pod was recreated in the last ${window}.`
    case 'migrated': return `The Pod moved to another GPU or node in the last ${window}.`
    case 'access_denied': return 'Its Pod is outside your access.'
    case 'no_pod_uid': return device.pod ? 'no Pod UID on readings.' : 'Readings are not attributed to any Pod.'
    default: return 'Radar could not judge this GPU.'
  }
}

function formatPercent(value: number | undefined): string {
  return value == null ? '?' : `${value < 10 ? Math.round(value * 10) / 10 : Math.round(value)}%`
}

function capitalize(text: string): string {
  return text.charAt(0).toUpperCase() + text.slice(1)
}

function advisoryDeviceLabel(device: GPUAdvisoryDevice): string {
  const gpu = device.gpu ? `GPU ${device.gpu}` : 'GPU'
  return device.pod ? `${device.pod.name} · ${gpu} on ${device.node}` : `${gpu} on ${device.node}`
}

export function PodUIDSetupHint() {
  return (
    <Notice title="GPU efficiency advisories need Pod UIDs on GPU readings">
      DCGM Exporter adds each Pod's UID to its readings only when started with <code>--kubernetes-enable-pod-uid</code> (or{' '}
      <code>DCGM_EXPORTER_KUBERNETES_ENABLE_POD_UID=true</code>; with the NVIDIA GPU Operator, set it under <code>dcgmExporter.env</code>).
      It is off by default. Turn it on, and the advisory can judge a Pod after 24 hours of readings.
    </Notice>
  )
}

/**
 * The efficiency advisory: whether each GPU has been compute-quiet for the
 * whole window. It refreshes less often than readings, so only decisions about
 * a GPU and Pod the current readings still show are rendered.
 */
function GPUAdvisorySection({ advisory, devices }: { advisory: GPUAdvisoryInput; devices: GPUDeviceTelemetry[] }) {
  const data = advisory.data
  if (data?.status !== 'available' || data.devices.length === 0) return null
  const hours = Math.round(data.windowSeconds / 3600)
  const window = `${hours}h`
  const threshold = data.thresholdPercent
  const current = data.devices.filter((d) => devices.some((device) => sameDevice(d, device)))
  const needsPodUID = current.some((d) => d.reason === 'no_pod_uid' && d.pod)
  const shown = current.filter((d) => d.fire || advisory.showReasons)
  if (!needsPodUID && shown.length === 0) return null
  const canScale = Boolean(data.reviewedActions?.length) && !advisory.stale && current.length === data.devices.length &&
    devices.every((device) => data.devices.some((d) => sameDevice(d, device)))
  return (
    <section aria-label="GPU efficiency advisory" className="space-y-2">
      <h4 className="text-[11px] font-semibold uppercase tracking-wider text-theme-text-tertiary">Efficiency advisory</h4>
      {advisory.refreshNotice}
      {needsPodUID && <PodUIDSetupHint />}
      {shown.map((device) => (
        <div key={`${device.node}/${device.uuid ?? device.gpu}/${device.pod?.uid ?? ''}`} className="card-inner text-xs" data-advisory={device.fire ? 'fire' : device.reason}>
          <div className="font-mono font-semibold text-theme-text-primary break-all">{advisoryDeviceLabel(device)}</div>
          {device.fire ? (
            <>
              <p className="mt-1 font-medium text-theme-text-primary">Compute-quiet: GPU compute under {threshold}% for {window}</p>
              <p className="mt-0.5 text-theme-text-secondary">
                {capitalize(gpuComputeMetricLabel(device.computeMetricFamily))}: p95 {formatPercent(device.p95Percent)}, p50 {formatPercent(device.p50Percent)}.
                {device.vramUsedBytes != null && ` VRAM in use at the latest reading: ${formatMemoryBytes(device.vramUsedBytes)}.`}
                {' '}Whether the GPU is still needed is the owner's call.
              </p>
            </>
          ) : (
            <p className="mt-1 text-theme-text-secondary">No advisory: {advisoryReasonText(device.reason, device, window, threshold)}</p>
          )}
        </div>
      ))}
      {canScale && advisory.scaleKind && advisory.onOpenScale && (
        <p className="text-xs text-theme-text-secondary">
          If this {advisory.scaleKind} is no longer needed, scaling it to 0 releases its GPUs.{' '}
          <button type="button" className="btn-secondary px-2 py-0.5 text-xs" onClick={advisory.onOpenScale}>Scale on Overview</button>
        </p>
      )}
    </section>
  )
}

/** Workload Metrics tab: per-Pod readings on exclusive GPUs, a device-scope notice on shared ones. */
export function WorkloadGPUTelemetryStrip({ input, advisory }: { input: GPUTelemetryInput; advisory?: GPUAdvisoryInput }) {
  const data = input.data
  const devices = useAgedDevices(input)
  if (data?.status !== 'available') {
    const noPods = data?.status === 'no_series_for_target' && data.pods === 0
    return (
      <div className="space-y-2">
        {input.refreshNotice}
        {noPods
          ? <Notice title="No GPU activity readings for this workload">It has no running Pods right now.</Notice>
          : <StateNotice input={input} emptyTitle="No GPU activity readings for this workload" />}
        <SourceLine />
      </div>
    )
  }
  const podDevices = devices.filter((device) => device.readingScope === 'pod' && device.pod)
  const sharedDevices = devices.filter((device) => !(device.readingScope === 'pod' && device.pod))
  return (
    <div className="space-y-2">
      {input.refreshNotice}
      <PartialNote reason={data.reason} />
      {data.podsTotal != null && data.pods != null && data.podsTotal > data.pods && (
        <p className="text-xs text-theme-text-secondary">Read for {data.pods} of {data.podsTotal} Pods.</p>
      )}
      {podDevices.map((device) => (
        <div key={`${device.pod!.uid ?? device.pod!.name}/${deviceKey(device)}`} className="card-inner">
          <div className="flex flex-wrap items-center gap-1.5 text-xs">
            <span className="font-mono font-semibold text-theme-text-primary break-all">{device.pod!.name}</span>
            <ProvenanceBadge provenance={device.provenance} />
            <Freshness device={device} />
          </div>
          <div className="mt-0.5 text-[11px] text-theme-text-tertiary">
            {deviceName(device)}{device.modelName ? ` · ${device.modelName}` : ''} on {device.node} · {gpuSharingLabel(device)}
          </div>
          <UnconfirmedSharing device={device} />
          <Readings device={device} />
        </div>
      ))}
      {sharedDevices.map((device) => {
        const slice = !!(device.migInstanceId || device.migProfile)
        const unit = slice ? 'MIG slice' : 'GPU'
        const whole = slice ? 'whole slice' : 'whole device'
        return (
          <div key={deviceKey(device)} className="card-inner" data-reading-scope="device">
            <div className="flex flex-wrap items-center gap-1.5 text-xs">
              <span className="font-semibold text-theme-text-primary">{deviceName(device)} on {device.node}</span>
              <Badge tone="structural" size="sm">{gpuSharingLabel(device)}</Badge>
              <Freshness device={device} />
            </div>
            <p className="mt-1 text-xs text-theme-text-secondary">
              {device.sharing === 'unknown'
                ? `Radar could not confirm whether this ${unit} is shared, so its reading covers the ${whole}.`
                : `This ${unit} is shared, so its reading covers the ${whole}. Radar does not split it between the Pods that use it.`}
            </p>
            <Attribution device={device} />
            <Readings device={device} scopeLabel={` · ${whole}`} />
          </div>
        )
      })}
      {advisory && <GPUAdvisorySection advisory={advisory} devices={devices} />}
      <SourceLine />
    </div>
  )
}
