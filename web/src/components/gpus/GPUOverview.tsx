import { useNavigate } from 'react-router-dom'
import { ArrowRight, ExternalLink } from 'lucide-react'
import {
  Badge,
  StatusDot,
  formatUpdatedAgo,
} from '@skyhook-io/k8s-ui'
import type {
  AcceleratorClass,
  DiscoverySource,
  GPUAttentionItem,
  GPUWorkspaceResponse,
} from '../../api/gpus'
import type { SelectedResource } from '../../types'
import { issuesPathForSubject } from '../../utils/page-links'
import {
  Notice,
  RefreshFailedNotice,
  ScreenBody,
  SectionTable,
  Sub,
  type TableColumn,
} from '../workspace/layout'
import { coverageLabel } from '../workspace/coverage'
import { useIsFeatureDisabled, useNavCustomization } from '../../context/NavCustomization'
import { useWorkspaceNavigate } from '../workspace/useWorkspaceNavigate'
import { gpusDevicesPath, gpusWorkloadsPath } from './routes'
import {
  IssueSeverityBadge,
  PhysicalInventorySummary,
  SharingBadge,
  UnitQuantityCell,
  issueSeverityToTone,
} from './shared'

export interface GPUOverviewProps {
  data: GPUWorkspaceResponse
  dataUpdatedAt: number
  isRefetchError: boolean
  refetchError: Error | null
  namespaces: string[]
  onInspect: (resource: SelectedResource) => void
  inspected: SelectedResource | null
}

const DISCOVERY_SOURCE_LABELS: Record<DiscoverySource, string> = {
  nodes: 'GPU Nodes',
  pods: 'GPU Pods',
  kueueWorkloads: 'Kueue GPU Workloads',
  resourceSlices: 'DRA ResourceSlices',
  resourceClaims: 'DRA ResourceClaims',
}

export function GPUOverview({
  data,
  dataUpdatedAt,
  isRefetchError,
  refetchError,
  namespaces,
  onInspect,
  inspected,
}: GPUOverviewProps) {
  const navigate = useWorkspaceNavigate()
  const routerNavigate = useNavigate()
  const navCustomization = useNavCustomization()
  const capacityDisabled = useIsFeatureDisabled('capacity')
  const openIssues = (row?: GPUAttentionItem) => {
    let path = '/issues'
    let search = ''
    if (row) {
      const base = issuesPathForSubject(
        {
          kind: row.kind,
          group: row.group,
          namespace: row.namespace ?? '',
          name: row.name,
        },
        row.namespace || undefined,
      )
      path = row.id ? `${base}&issue=${encodeURIComponent(row.id)}` : base
      const qIdx = path.indexOf('?')
      search = qIdx >= 0 ? path.slice(qIdx) : ''
    }
    const takeoverHref = navCustomization.fleetTakeoverHref?.('issues', search)
    if (takeoverHref) {
      if (navCustomization.onHostNavigate) navCustomization.onHostNavigate(takeoverHref)
      else window.location.assign(takeoverHref)
      return
    }
    routerNavigate(path)
  }
  const canOpenCapacity = data.capacityAccessible && !capacityDisabled
  const nodesDenied = data.coverage.nodes?.state === 'denied'
  const podsPartialOrDenied =
    data.coverage.pods?.state === 'partial' || data.coverage.pods?.state === 'denied'

  const gpuClasses = data.classes.filter((c) => c.family === 'gpu')
  const otherClasses = data.classes.filter((c) => c.family === 'other_accelerator')

  const workloadScopeLabel =
    namespaces.length > 0 ? namespaces.join(', ') : 'all namespaces'

  const openClassRow = (row: AcceleratorClass) => {
    // Small-cluster polish: when a class sits on a single readable node,
    // clicking opens that Node directly instead of an intermediate 1-row list.
    if (row.nodes.value === 1 && row.singleNodeName && !nodesDenied) {
      onInspect({ kind: 'Node', group: '', namespace: '', name: row.singleNodeName })
      return
    }
    navigate(gpusDevicesPath(row.id))
  }

  const classColumns: TableColumn<AcceleratorClass>[] = [
    {
      header: 'Class',
      width: '28%',
      cell: (row) => (
        <div className="min-w-0">
          <div className="font-medium text-theme-text-primary">
            {row.product}
          </div>
          <Sub>
            <span className="font-mono text-[11px]">{row.resourceKey}</span>
            {row.nodes.value === 1 && row.singleNodeName && !nodesDenied ? (
              <span className="ml-1.5 text-theme-text-tertiary">· {row.singleNodeName}</span>
            ) : null}
          </Sub>
        </div>
      ),
    },
    {
      header: 'Sharing',
      width: '18%',
      cell: (row) => (
        <SharingBadge
          sharing={row.sharing}
          sharingFactor={row.sharingFactor}
          migProfile={row.migProfile}
        />
      ),
    },
    {
      header: 'Nodes',
      width: '10%',
      cell: (row) => (
        <UnitQuantityCell
          fact={row.nodes}
          title={
            nodesDenied
              ? 'Nodes your readable Pods run on (list nodes denied)'
              : undefined
          }
        />
      ),
    },
    {
      header: 'Allocatable',
      width: '18%',
      cell: (row) => (
        <UnitQuantityCell
          fact={row.allocatable}
          unitLabel={row.unitLabel}
          title={
            nodesDenied
              ? 'Node supply is unknown because list nodes is denied.'
              : undefined
          }
        />
      ),
    },
    {
      header: 'Requested',
      width: '18%',
      cell: (row) => (
        <UnitQuantityCell
          fact={row.requested}
          unitLabel={row.unitLabel}
          title={
            row.sharing === 'dra'
              ? 'DRA device allocation is tracked via ResourceClaims rather than Pod extended resource requests.'
              : podsPartialOrDenied
                ? `Pod requests coverage: ${coverageLabel(data.coverage.pods)}`
                : undefined
          }
        />
      ),
    },
    {
      header: 'Issues',
      width: '8%',
      cell: (row) =>
        row.attentionCount > 0 ? (
          <Badge severity="warning" size="sm">
            {row.attentionCount}
          </Badge>
        ) : (
          <span className="text-xs text-theme-text-tertiary">—</span>
        ),
    },
  ]

  const attentionColumns: TableColumn<GPUAttentionItem>[] = [
    {
      header: 'Severity',
      width: '12%',
      cell: (row) => (
        <span className="inline-flex items-center gap-1.5">
          <StatusDot tone={issueSeverityToTone(row.severity)} size="sm" />
          <IssueSeverityBadge severity={row.severity} />
        </span>
      ),
    },
    {
      header: 'Resource',
      width: '28%',
      cell: (row) => (
        <div className="min-w-0">
          <div className="flex items-center gap-1.5">
            <Badge kind={row.kind} size="sm">
              {row.kind}
            </Badge>
            <span className="truncate font-medium text-theme-text-primary">{row.name}</span>
          </div>
          {row.namespace && <Sub>{row.namespace}</Sub>}
        </div>
      ),
    },
    {
      header: 'Issue',
      width: '44%',
      cell: (row) => (
        <div className="min-w-0">
          <div className="text-sm text-theme-text-primary break-words">{row.title}</div>
          {row.reason && row.reason !== row.title && (
            <Sub>
              <span className="font-mono text-[11px]">{row.reason}</span>
            </Sub>
          )}
        </div>
      ),
    },
    {
      header: '',
      width: '16%',
      className: 'text-right',
      cell: (row) => (
        <button
          type="button"
          onClick={(e) => {
            e.stopPropagation()
            // Attention is cluster-wide, so navigate directly with the issue's
            // own namespace + issue ID (and Hub fleet takeover when embedded)
            // instead of inheriting the GPU Workloads Namespace Picker.
            openIssues(row)
          }}
          className="inline-flex items-center gap-1 text-xs font-medium text-accent hover:underline"
        >
          <span>See in Issues</span>
          <ExternalLink className="h-3 w-3" />
        </button>
      ),
    },
  ]

  const pendingPods = data.waiting.unscheduledGpuPods
  const hasPendingPods = pendingPods.value !== null && pendingPods.value > 0

  return (
    <ScreenBody>
      <div className="flex flex-wrap items-baseline justify-between gap-2">
        <div>
          <h1 className="text-lg font-semibold text-theme-text-primary">GPUs</h1>
          <div className="mt-0.5 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-theme-text-tertiary">
            <span>
              Devices: whole cluster · Workloads: <span className="text-theme-text-secondary">{workloadScopeLabel}</span>
            </span>
            {data.forcedNamespace && (
              <span>· Pinned to namespace {data.forcedNamespace}</span>
            )}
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

      {!nodesDenied && podsPartialOrDenied && (
        <Notice>
          Pod visibility is limited ({coverageLabel(data.coverage.pods)}), so Requested counts are
          lower bounds or unavailable.
        </Notice>
      )}

      {data.attention.length > 0 && (
        <SectionTable
          title="Needs attention"
          subtitle={
            <span>
              {data.attentionLowerBound ? '≥' : ''}
              {data.attentionTotal} active GPU-related {data.attentionTotal === 1 ? 'issue' : 'issues'}
            </span>
          }
          columns={attentionColumns}
          rows={data.attention}
          rowKey={(r) => r.id}
          rowResource={(r) => ({
            kind: r.kind,
            group: r.group ?? '',
            namespace: r.namespace ?? '',
            name: r.name,
          })}
          onInspect={onInspect}
          inspected={inspected}
          empty="No active GPU issues."
          minWidth={760}
          footer={
            data.attentionTotal > data.attention.length ? (
              <button
                type="button"
                onClick={() => openIssues()}
                className="inline-flex items-center gap-1 text-accent hover:underline"
              >
                <span>
                  +{data.attentionTotal - data.attention.length} more in Issues
                </span>
                <ArrowRight className="h-3 w-3" />
              </button>
            ) : undefined
          }
        />
      )}

      {gpuClasses.length > 0 && (
        <SectionTable
          title="Accelerator classes"
          subtitle={
            <span className="inline-flex flex-wrap items-center gap-x-3 gap-y-1">
              <span>Supply is cluster-wide. Requested counts are from Pod requests, not measured use.</span>
              <PhysicalInventorySummary inventory={data.physicalInventory} />
            </span>
          }
          columns={classColumns}
          rows={gpuClasses}
          rowKey={(r) => r.id}
          onRowClick={openClassRow}
          empty="No GPU classes observed."
          minWidth={780}
          footer={
            <div className="flex flex-wrap items-center justify-between gap-2">
              <span className="text-xs text-theme-text-tertiary">
                Click a class to inspect its devices
                {gpuClasses.some((c) => c.nodes.value === 1 && c.singleNodeName && !nodesDenied)
                  ? ' (single-node classes open the Node directly).'
                  : '.'}
              </span>
              <div className="flex items-center gap-4 text-xs">
                <button
                  type="button"
                  onClick={() => navigate(gpusDevicesPath())}
                  className="inline-flex items-center gap-1 text-accent hover:underline"
                >
                  <span>All devices</span>
                  <ArrowRight className="h-3 w-3" />
                </button>
                <button
                  type="button"
                  onClick={() => navigate(gpusWorkloadsPath())}
                  className="inline-flex items-center gap-1 text-accent hover:underline"
                >
                  <span>
                    {data.workloadsInScope
                      ? `Workloads (${data.workloadsInScope.lowerBound ? '≥' : ''}${data.workloadsInScope.total})`
                      : 'Workloads'}
                  </span>
                  <ArrowRight className="h-3 w-3" />
                </button>
              </div>
            </div>
          }
        />
      )}

      {otherClasses.length > 0 && (
        <SectionTable
          title="Other accelerators (not counted as GPUs)"
          subtitle="Neuron, TPU, and Gaudi devices stay in their own units and never feed GPU totals."
          columns={classColumns}
          rows={otherClasses}
          rowKey={(r) => r.id}
          onRowClick={openClassRow}
          empty="No other accelerators observed."
          minWidth={780}
        />
      )}

      {gpuClasses.length === 0 && otherClasses.length === 0 && (
        <Notice>
          GPU demand was detected (
          {data.discoverySources
            .map((src) => DISCOVERY_SOURCE_LABELS[src] ?? src)
            .join(', ')}
          ), but no nodes currently advertise allocatable GPU inventory.
        </Notice>
      )}

      <div className="flex flex-col gap-2 border-t border-theme-border-subtle pt-3 text-xs text-theme-text-tertiary">
        {data.telemetry && (
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span>
              <span className="font-medium text-theme-text-secondary">GPU activity:</span>{' '}
              {data.telemetry.state === 'not_queried'
                ? 'not enabled yet'
                : data.telemetry.state === 'configured_failed'
                  ? 'unavailable'
                  : 'not connected'}
              {data.telemetry.detail ? ` · ${data.telemetry.detail}` : ''}
            </span>
          </div>
        )}

        <div className="flex flex-wrap items-center justify-between gap-2">
          <span>
            <span className="font-medium text-theme-text-secondary">Scheduling &amp; queueing:</span>{' '}
            {hasPendingPods ? (
              <>
                <span className="font-mono text-theme-text-primary">
                  {pendingPods.certainty !== 'exact' ? '≥' : ''}
                  {pendingPods.value}
                </span>{' '}
                GPU {pendingPods.value === 1 ? 'Pod' : 'Pods'} pending.{' '}
              </>
            ) : null}
            {canOpenCapacity
              ? 'Cluster scheduling, node provisioning, and Kueue admission live in Capacity.'
              : capacityDisabled
                ? 'View your active and pending GPU workloads.'
                : 'Node-level Capacity requires cluster-wide Node read access; view your readable GPU workloads instead.'}
          </span>
          {canOpenCapacity ? (
            <button
              type="button"
              onClick={() => navigate('/capacity')}
              className="inline-flex items-center gap-1 font-medium text-accent hover:underline"
            >
              <span>Open in Capacity</span>
              <ArrowRight className="h-3 w-3" />
            </button>
          ) : (
            <button
              type="button"
              onClick={() => navigate(gpusWorkloadsPath())}
              className="inline-flex items-center gap-1 font-medium text-accent hover:underline"
            >
              <span>View your GPU workloads</span>
              <ArrowRight className="h-3 w-3" />
            </button>
          )}
        </div>
      </div>
    </ScreenBody>
  )
}
