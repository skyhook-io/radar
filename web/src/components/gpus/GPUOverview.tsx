import { Info } from 'lucide-react'
import { CertaintyGlyph, Tooltip, formatUpdatedAgo } from '@skyhook-io/k8s-ui'
import type {
  AcceleratorClass,
  DiscoverySource,
  GPUAdvisoriesResponse,
  GPUWorkspaceResponse,
} from '../../api/gpus'
import type { SelectedResource } from '../../types'
import {
  Notice,
  RefreshFailedNotice,
  ScreenBody,
} from '../workspace/layout'
import { coverageLabel } from '../workspace/coverage'
import { useNavCustomization } from '../../context/NavCustomization'
import { useWorkspaceNavigate } from '../workspace/useWorkspaceNavigate'
import { gpusDevicesPath, gpusWorkloadsPath } from './routes'
import { GPUAllocationCard, GPUStackStrip } from './GPUAllocationCard'
import { GPUNeedsAttentionCard } from './GPUNeedsAttentionCard'
import { GPUHoldersCard } from './GPUHoldersCard'

export interface GPUOverviewProps {
  data: GPUWorkspaceResponse
  dataUpdatedAt: number
  isRefetchError: boolean
  refetchError: Error | null
  namespaces: string[]
  onInspect: (resource: SelectedResource) => void
  inspected: SelectedResource | null
  /** The fleet efficiency advisory; absent while it is off or this Radar predates it. */
  advisory?: GPUAdvisoriesResponse
}

const DISCOVERY_SOURCE_LABELS: Record<DiscoverySource, string> = {
  nodes: 'GPU Nodes',
  pods: 'GPU Pods',
  kueueWorkloads: 'Kueue GPU Workloads',
  resourceSlices: 'DRA ResourceSlices',
  resourceClaims: 'DRA ResourceClaims',
}

function openMetricsSettings() {
  window.dispatchEvent(new CustomEvent('radar:open-settings', { detail: { section: 'prometheus' } }))
}

export function GPUOverview({
  data,
  dataUpdatedAt,
  isRefetchError,
  refetchError,
  namespaces,
  onInspect,
  inspected,
  advisory,
}: GPUOverviewProps) {
  const navigate = useWorkspaceNavigate()
  const navCustomization = useNavCustomization()
  const settingsAvailable = !navCustomization.embedded

  const nodesState = data.coverage.nodes?.state
  const nodesDenied = nodesState === 'denied'
  const nodesUnreadable =
    nodesState !== undefined && nodesState !== 'full' && nodesState !== 'partial'
  const nodesIncomplete =
    nodesState !== undefined && nodesState !== 'full'
  const podsIncomplete =
    data.coverage.pods?.state !== undefined && data.coverage.pods.state !== 'full'
  const slicesIncomplete =
    data.coverage.resourceSlices?.state !== undefined &&
    data.coverage.resourceSlices.state !== 'full' &&
    data.coverage.resourceSlices.state !== 'notInstalled'
  const podsCoverageText = coverageLabel(data.coverage.pods)

  const hasGpuClasses = data.classes.some((c) => c.family === 'gpu')
  const workloadScopeLabel =
    namespaces.length > 0 ? namespaces.join(', ') : 'all namespaces'

  const openClassRow = (row: AcceleratorClass) => {
    // Route DRA classes directly to Devices — even on a single Node or when
    // list Nodes is unreadable — so operators see readable ResourceSlice rows and
    // blocking-taint status directly instead of an empty Workloads fallback.
    if (row.sharing === 'dra') {
      navigate(gpusDevicesPath(row.id))
      return
    }
    if (row.nodes.value === 1 && row.singleNodeName && !nodesUnreadable) {
      onInspect({ kind: 'Node', group: '', namespace: '', name: row.singleNodeName })
      return
    }
    // When Nodes are unreadable (denied, uncached, syncing, or error) and a
    // fallback class comes solely from pending Pods (zero observed bound Nodes),
    // route to all-readable-namespaces Workloads for that class via local
    // ?scope=all without mutating the user's global Namespace Picker.
    if (nodesUnreadable && (row.nodes.value === null || row.nodes.value === 0)) {
      navigate(gpusWorkloadsPath(row.id, undefined, namespaces.length > 0))
      return
    }
    navigate(gpusDevicesPath(row.id))
  }

  const prometheusStatusNode = data.prometheus ? (
    <div className="flex items-center gap-2">
      <Tooltip
        content={
          data.prometheus.detail ||
          'Radar shows Kubernetes allocation here; live DCGM Exporter GPU utilization is not queried in this view yet.'
        }
      >
        <span className="inline-flex cursor-help items-center gap-1 text-theme-text-tertiary">
          <span>
            Prometheus:{' '}
            <span className="text-theme-text-secondary">
              {data.prometheus.state === 'connected'
                ? 'connected'
                : data.prometheus.state === 'configured_failed'
                  ? 'unreachable'
                  : data.prometheus.state === 'unknown'
                    ? 'unverified'
                    : 'not connected'}
            </span>
          </span>
          <Info className="h-3 w-3" />
        </span>
      </Tooltip>
      {settingsAvailable && data.prometheus.state === 'configured_failed' && (
        <button
          type="button"
          onClick={openMetricsSettings}
          className="font-medium text-accent hover:underline"
        >
          Settings
        </button>
      )}
    </div>
  ) : null

  const pendingPods = data.waiting.unscheduledGpuPods
  const hasPendingPods = pendingPods.value !== null && pendingPods.value > 0
  const pendingUnknown = pendingPods.certainty === 'unknown'
  const pendingPartialZero =
    pendingPods.certainty === 'lower_bound' && pendingPods.value === 0

  const pendingReqsByKey = data.waiting.unscheduledRequestsByKey ?? []
  const pendingReqsSummary =
    pendingReqsByKey.length > 0
      ? (() => {
          const prefix = pendingPods.certainty !== 'exact' ? '≥' : ''
          const shown = pendingReqsByKey
            .slice(0, 2)
            .map((r) => `${prefix}${r.quantity.toLocaleString()} ${r.resourceKey}`)
            .join(', ')
          return pendingReqsByKey.length > 2
            ? `${shown} +${pendingReqsByKey.length - 2} more`
            : shown
        })()
      : ''

  const pendingDemandBadge = hasPendingPods ? (
    <Tooltip content="Unscheduled, ungated, non-DaemonSet GPU Pods. Requested quantities are grouped by Kubernetes resource key so distinct scheduler units (e.g. nvidia.com/gpu, MIG, amd.com/gpu, Intel) are never combined; Kueue pre-Pod queues live in Capacity.">
      <span className="inline-flex items-center gap-1.5 font-medium tabular-nums text-accent">
        <span className="h-2 w-2 rounded-full bg-accent" />
        <span>
          {pendingPods.certainty !== 'exact' ? '≥' : ''}
          {pendingPods.value?.toLocaleString()}{' '}
          {pendingPods.value === 1 ? 'GPU pod' : 'GPU pods'} pending
        </span>
        {pendingReqsSummary && (
          <span className="text-xs font-normal text-theme-text-tertiary">
            ({pendingReqsSummary})
          </span>
        )}
      </span>
    </Tooltip>
  ) : pendingPartialZero ? (
    <span className="inline-flex items-center gap-1 text-xs text-theme-text-tertiary">
      <span>No pending GPU pods seen</span>
      <CertaintyGlyph
        certainty="lower_bound"
        title="No pending GPU Pods confirmed; Pod, DRA ResourceClaim, or unallocated DRA claim visibility is incomplete."
      />
    </span>
  ) : pendingUnknown ? (
    <span className="inline-flex items-center gap-1 text-xs text-theme-text-tertiary">
      <span>Pending demand unavailable</span>
      <CertaintyGlyph
        certainty="unknown"
        title={`Unscheduled GPU Pod count unavailable (${podsCoverageText || 'limited Pod access'}).`}
      />
    </span>
  ) : null

  return (
    <ScreenBody>
      <div className="@container/gpus min-w-0 space-y-5">
      <div className="flex flex-wrap items-baseline justify-between gap-2">
        <div>
          <h1 className="text-lg font-semibold text-theme-text-primary">GPUs</h1>
          <div className="mt-0.5 flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-theme-text-tertiary">
            <span>
              Supply &amp; Attention:{' '}
              {nodesIncomplete || podsIncomplete || slicesIncomplete || data.attentionLowerBound
                ? 'readable cluster scope'
                : 'whole cluster'}{' '}
              · Holders &amp; Workloads:{' '}
              <span className="text-theme-text-secondary">{workloadScopeLabel}</span>
            </span>
            {data.forcedNamespace && <span>· Pinned to namespace {data.forcedNamespace}</span>}
          </div>
        </div>
        {dataUpdatedAt > 0 && (
          <span className="text-xs text-theme-text-tertiary">
            Updated {formatUpdatedAgo(Date.now() - dataUpdatedAt)}
          </span>
        )}
      </div>

      <RefreshFailedNotice
        queries={[{ isRefetchError, error: refetchError, dataUpdatedAt }]}
      />

      {nodesDenied && (
        <Notice>
          You don&apos;t have access to list Nodes, so cluster GPU supply is unknown. Shown below are
          accelerator requests from Pods you can read.
        </Notice>
      )}

      {!nodesDenied && podsIncomplete && (
        <Notice>
          Pod visibility is limited ({podsCoverageText}), so Requested counts are lower bounds or
          unavailable.
        </Notice>
      )}

      {!nodesDenied && slicesIncomplete && hasGpuClasses && (
        <Notice>
          DRA ResourceSlices visibility is limited ({coverageLabel(data.coverage.resourceSlices)}),
          so DRA GPU supply may be incomplete.
        </Notice>
      )}

      {!hasGpuClasses && (
        <Notice>
          <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1">
            <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
              <span>
                GPU demand was detected (
                {data.discoverySources
                  .map((src) => DISCOVERY_SOURCE_LABELS[src] ?? src)
                  .join(', ')}
                ),{' '}
                {data.coverage.nodes?.state && data.coverage.nodes.state !== 'full'
                  ? `but node inventory is ${coverageLabel(data.coverage.nodes) || data.coverage.nodes.state} so allocatable GPU supply cannot be verified.`
                  : slicesIncomplete
                    ? `but no nodes advertise extended GPU resources and DRA ResourceSlices visibility is ${coverageLabel(data.coverage.resourceSlices) || data.coverage.resourceSlices?.state}, so DRA supply cannot be verified.`
                    : data.physicalInventory.total.certainty !== 'exact'
                      ? 'but allocatable GPU supply cannot be verified with current cluster coverage.'
                      : 'but no nodes currently advertise allocatable GPU inventory.'}
              </span>
              {data.classes.length === 0 && pendingDemandBadge}
            </div>
            {data.classes.length === 0 && prometheusStatusNode}
          </div>
        </Notice>
      )}

      {data.classes.length === 0 && (
        <GPUStackStrip
          stack={data.stack}
          coverage={data.coverage.daemonSets}
          onInspect={onInspect}
          standalone
        />
      )}

      {data.classes.length > 0 && (
        <GPUAllocationCard
          data={data}
          pendingDemandBadge={pendingDemandBadge}
          prometheusStatusNode={prometheusStatusNode}
          onOpenClassRow={openClassRow}
          onInspect={onInspect}
          advisory={advisory}
        />
      )}

      <div className="grid grid-cols-1 items-start gap-4 @[900px]/gpus:grid-cols-2">
        <GPUNeedsAttentionCard
          data={data}
          namespaces={namespaces}
          inspected={inspected}
          onInspect={onInspect}
          advisory={advisory}
        />

        <GPUHoldersCard
          data={data}
          namespaces={namespaces}
          inspected={inspected}
          onInspect={onInspect}
        />
      </div>
      </div>
    </ScreenBody>
  )
}
