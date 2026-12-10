import type { ReactNode } from 'react'
import { Badge } from '../ui/Badge'
import { Tooltip } from '../ui/Tooltip'
import { ClusterScopeNote } from '../ui/ClusterScopeNote'
import { isClusterScopeWithheld } from '../../types/cluster-scope'
import { formatMemoryBytes } from '../../utils/format'
import { useNow } from '../../hooks/useNow'
import type { GPUDeviceTelemetry, GPUPodRef, GPUTelemetryResponse } from '../../types/gpu-telemetry'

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

const STATE_TITLES: Record<string, string> = {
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

/** Node detail: one row per observed GPU or MIG slice. */
export function NodeGPUTelemetryStrip({ input }: { input: GPUTelemetryInput }) {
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
  return (
    <div className="space-y-2">
      {input.refreshNotice}
      <PartialNote reason={data.reason} />
      {devices.map((device) => (
        <div key={deviceKey(device)} className="card-inner" data-gpu-device={device.gpu}>
          <div className="flex flex-wrap items-center gap-1.5 text-xs">
            <span className="font-semibold text-theme-text-primary">{deviceName(device)}</span>
            {device.modelName && <span className="text-theme-text-tertiary">{device.modelName}</span>}
            <Badge tone="structural" size="sm">{gpuSharingLabel(device)}</Badge>
            <Freshness device={device} />
          </div>
          <Attribution device={device} />
          <UnconfirmedSharing device={device} />
          <Readings device={device} />
        </div>
      ))}
      <SourceLine />
    </div>
  )
}

/** Workload Metrics tab: per-Pod readings on exclusive GPUs, a device-scope notice on shared ones. */
export function WorkloadGPUTelemetryStrip({ input }: { input: GPUTelemetryInput }) {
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
      <SourceLine />
    </div>
  )
}
