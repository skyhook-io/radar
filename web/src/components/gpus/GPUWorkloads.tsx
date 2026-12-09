import { useEffect, useMemo, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { Cpu, Search, X } from 'lucide-react'
import {
  Badge,
  RadarUpgradeNote,
  StatusDot,
  TruncatedText,
  formatUpdatedAgo,
  type StatusTone,
} from '@skyhook-io/k8s-ui'
import { useGPUWorkloads, type GPUWorkloadRow } from '../../api/gpus'
import { RadarFeatureUnsupportedError } from '../../api/radarFeatures'
import type { SelectedResource } from '../../types'
import {
  FilterChips,
  Notice,
  RefreshFailedNotice,
  ScreenBody,
  ScreenEmptyState,
  SectionTable,
  Sub,
  namespaceChip,
  type TableColumn,
} from '../workspace/layout'
import { INCOMPLETE_COVERAGE_STATES, coverageLabel } from '../workspace/coverage'
import { GPUUndiscoveredState } from './shared'

const PAGE_SIZE = 50

export interface GPUWorkloadsProps {
  namespaces: string[]
  onClearNamespaces: () => void
  onInspect: (resource: SelectedResource) => void
  inspected: SelectedResource | null
}

function workloadStatusTone(status: GPUWorkloadRow['status']): StatusTone {
  switch (status) {
    case 'running':
      return 'healthy'
    case 'pending':
    case 'degraded':
      return 'degraded'
  }
}

export function GPUWorkloads({
  namespaces,
  onClearNamespaces,
  onInspect,
  inspected,
}: GPUWorkloadsProps) {
  const [params, setParams] = useSearchParams()
  const classFilter = params.get('class') ?? ''
  const [search, setSearch] = useState('')
  const [offset, setOffset] = useState(0)

  const nsKey = namespaces.join(',')
  useEffect(() => {
    setOffset(0)
  }, [nsKey, classFilter])

  const query = useGPUWorkloads({
    namespaces,
    classId: classFilter || undefined,
    q: search || undefined,
    limit: PAGE_SIZE,
    offset,
  })

  const clearClassFilter = () => {
    const next = new URLSearchParams(params)
    next.delete('class')
    setParams(next, { replace: true })
    setOffset(0)
  }

  const data = query.data
  const activeClass = useMemo(
    () => data?.classes.find((c) => c.id === classFilter),
    [data?.classes, classFilter],
  )
  if (query.isError && !data) {
    if (query.error instanceof RadarFeatureUnsupportedError) {
      return (
        <div className="flex min-h-0 flex-1 items-center justify-center p-6">
          <RadarUpgradeNote requirement={query.error.radarUpgrade} />
        </div>
      )
    }
    return (
      <ScreenEmptyState
        icon={Cpu}
        title="Could not load GPU workloads"
        detail={
          query.error instanceof Error
            ? query.error.message
            : 'Unexpected error while reading GPU workloads.'
        }
        action={
          <button
            type="button"
            onClick={() => query.refetch()}
            className="btn-brand mt-4 px-4 py-2 text-sm font-medium"
          >
            Retry
          </button>
        }
      />
    )
  }
  const singleNamespacePicked = namespaces.length === 1

  const chips = [
    ...namespaceChip(namespaces, onClearNamespaces),
    ...(classFilter
      ? [{ label: `Class: ${activeClass?.product ?? classFilter}`, onClear: clearClassFilter }]
      : []),
  ]

  // Definitive empty-namespace state applies ONLY when Pod coverage for EVERY
  // picked namespace is confirmed readable — never when Pods are denied,
  // syncing, uncached, errored, or partial without positive membership in
  // allowedNamespaces (cluster-wide partial reads omit deniedNamespaces).
  const podsCoverage = data?.coverage.pods
  const claimsCoverage = data?.coverage.resourceClaims

  if (data && data.discovered === false) {
    return (
      <GPUUndiscoveredState
        coverage={data.coverage}
        unresolvedDemand={Boolean(data.unresolvedDemand)}
      />
    )
  }
  const claimsReadableForSelection =
    !claimsCoverage ||
    claimsCoverage.state === 'notInstalled' ||
    claimsCoverage.state === 'full' ||
    (claimsCoverage.state === 'partial' &&
      namespaces.every(
        (ns) =>
          (claimsCoverage.allowedNamespaces?.includes(ns) ?? false) &&
          !claimsCoverage.deniedNamespaces?.includes(ns) &&
          !claimsCoverage.uncachedNamespaces?.includes(ns),
      ))
  const selectedNamespacesReadable =
    claimsReadableForSelection &&
    (podsCoverage?.state === 'full' ||
      (podsCoverage?.state === 'partial' &&
        namespaces.every(
          (ns) =>
            (podsCoverage.allowedNamespaces?.includes(ns) ?? false) &&
            !podsCoverage.deniedNamespaces?.includes(ns) &&
            !podsCoverage.uncachedNamespaces?.includes(ns),
        )))

  if (
    data &&
    data.total === 0 &&
    namespaces.length > 0 &&
    selectedNamespacesReadable &&
    !data.unresolvedDemand &&
    !search.trim() &&
    !classFilter
  ) {
    const nsText =
      namespaces.length === 1
        ? `namespace ${namespaces[0]}`
        : `namespaces ${namespaces.join(', ')}`
    const detail =
      data.visibleTotal > 0
        ? `There ${data.visibleTotal === 1 ? 'is' : 'are'} ${data.visibleTotal} active GPU ${data.visibleTotal === 1 ? 'workload' : 'workloads'} in other namespaces you can read. Hardware supply on the Overview stays cluster-wide.`
        : 'No active Pods are currently requesting GPUs in this namespace or other readable namespaces.'
    return (
      <ScreenEmptyState
        icon={Cpu}
        title={`No GPU workloads in ${nsText}`}
        detail={detail}
        action={
          <button
            type="button"
            onClick={onClearNamespaces}
            className="btn-brand mt-4 px-4 py-2 text-sm font-medium"
          >
            Show all namespaces
          </button>
        }
      />
    )
  }

  const columns: TableColumn<GPUWorkloadRow>[] = [
    {
      header: 'Workload',
      width: singleNamespacePicked ? '34%' : '26%',
      cell: (row) => (
        <div className="min-w-0">
          <div className="flex items-center gap-1.5 min-w-0">
            <Badge kind={row.ref.kind} size="sm">
              {row.ref.kind}
            </Badge>
            <TruncatedText text={row.ref.name} className="font-medium text-theme-text-primary" />
          </div>
          {row.issues.length > 0 && (
            <Sub>{row.issues[0].title}</Sub>
          )}
        </div>
      ),
    },
    ...(!singleNamespacePicked
      ? [
          {
            header: 'Namespace',
            width: '14%',
            cell: (row: GPUWorkloadRow) => (
              <TruncatedText
                text={row.ref.namespace || '—'}
                className="text-sm text-theme-text-secondary"
              />
            ),
          },
        ]
      : []),
    {
      header: 'Requested',
      width: '24%',
      cell: (row) => (
        <div className="space-y-0.5">
          {row.requests.map((req) => (
            <div
              key={req.id}
              className="font-mono text-xs text-theme-text-primary tabular-nums"
            >
              <span>
                {req.quantity.toLocaleString()}{' '}
                <span className="font-sans text-theme-text-secondary">{req.unitLabel}</span>
              </span>
              {req.product && (
                <span className="ml-1.5 font-sans text-theme-text-tertiary">· {req.product}</span>
              )}
            </div>
          ))}
        </div>
      ),
    },
    {
      header: 'Pods',
      width: '16%',
      cell: (row) => (
        <div className="flex items-center gap-1.5 text-xs">
          <StatusDot tone={workloadStatusTone(row.status)} size="sm" />
          <span className="font-mono text-theme-text-primary">
            {row.runningPods}/{row.podCount}
          </span>
          <span className="text-theme-text-tertiary">
            {row.pendingPods > 0
              ? `${row.pendingPods} pending`
              : row.unknownPods > 0
                ? `${row.unknownPods} unknown`
                : 'running'}
          </span>
        </div>
      ),
    },
    {
      header: 'Nodes',
      width: '20%',
      cell: (row) =>
        row.nodeCount === 0 ? (
          <span className="text-xs text-theme-text-tertiary">Unscheduled</span>
        ) : (
          <div className="min-w-0 font-mono text-xs text-theme-text-secondary">
            <TruncatedText text={row.nodes.join(', ')} />
            {row.nodeCount > row.nodes.length && (
              <Sub>+{row.nodeCount - row.nodes.length} more nodes</Sub>
            )}
          </div>
        ),
    },
  ]

  const podsIncomplete = Boolean(
    podsCoverage?.state && INCOMPLETE_COVERAGE_STATES.has(podsCoverage.state),
  )
  const claimsIncomplete = Boolean(
    claimsCoverage?.state && INCOMPLETE_COVERAGE_STATES.has(claimsCoverage.state),
  )
  const hasFilters = Boolean(search.trim() || classFilter)
  const emptyWorkloadsMessage =
    podsCoverage?.state === 'syncing' || claimsCoverage?.state === 'syncing'
      ? 'GPU workloads are still syncing — Pods or DRA ResourceClaims are still loading.'
      : podsIncomplete || claimsIncomplete
        ? hasFilters
          ? 'No visible GPU workloads match this filter; workload visibility is limited with your current access or cache scope.'
          : 'GPU workload visibility is unavailable or incomplete with your current access or cache scope.'
        : data?.unresolvedDemand
          ? 'No resolved GPU workloads match this filter yet; pending Pods with unresolved DRA claims are present in this scope.'
          : hasFilters
            ? 'No active GPU workloads match this filter.'
            : 'No active GPU workloads.'

  return (
    <ScreenBody>
      <div className="flex flex-wrap items-baseline justify-between gap-2">
        <div>
          <h1 className="text-lg font-semibold text-theme-text-primary">GPU workloads</h1>
          <div className="mt-0.5 text-xs text-theme-text-tertiary">
            Non-terminal Pods requesting accelerators, grouped by highest readable controller root.
          </div>
        </div>
        {query.dataUpdatedAt > 0 && (
          <span className="text-xs text-theme-text-tertiary">
            Updated {formatUpdatedAgo(Date.now() - query.dataUpdatedAt)}
          </span>
        )}
      </div>

      <RefreshFailedNotice queries={[query]} />

      {podsIncomplete && data && (
        <Notice>
          Pod visibility is limited ({coverageLabel(data.coverage.pods)}); workloads in unread
          namespaces are not shown.
        </Notice>
      )}

      {claimsIncomplete && data && (
        <Notice>
          DRA ResourceClaim visibility is limited ({coverageLabel(data.coverage.resourceClaims)});
          DRA-only GPU workloads in unread namespaces may not be shown.
        </Notice>
      )}

      {data?.unresolvedDemand && (
        <Notice>
          One or more pending Pods in this scope reference unresolved DRA claims or DeviceClasses
          whose GPU device type is not yet allocated, so workload counts are lower bounds.
        </Notice>
      )}

      <div className="flex flex-wrap items-center gap-2.5">
        <div className="relative w-full max-w-xs">
          <Search className="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-theme-text-tertiary" />
          <input
            type="text"
            value={search}
            onChange={(e) => {
              setSearch(e.target.value)
              setOffset(0)
            }}
            placeholder="Filter workloads, namespaces, or nodes…"
            aria-label="Filter GPU workloads"
            className="w-full rounded-lg border border-theme-border bg-theme-surface py-1.5 pl-8 pr-7 text-sm text-theme-text-primary placeholder:text-theme-text-disabled focus:border-accent focus:outline-none"
          />
          {search && (
            <button
              type="button"
              onClick={() => {
                setSearch('')
                setOffset(0)
              }}
              aria-label="Clear search"
              className="absolute right-2 top-1/2 -translate-y-1/2 rounded p-0.5 text-theme-text-tertiary hover:bg-theme-hover"
            >
              <X className="h-3.5 w-3.5" />
            </button>
          )}
        </div>
        <FilterChips chips={chips} />
        {data && data.total > 0 && (
          <span className="ml-auto text-xs text-theme-text-tertiary">
            Showing {data.offset + 1}–{data.offset + data.items.length} of {data.total}
          </span>
        )}
      </div>

      {query.isPending && !data ? (
        <div className="space-y-3">
          {[1, 2, 3].map((i) => (
            <div key={i} className="h-14 animate-pulse rounded-xl border border-theme-border bg-theme-surface" />
          ))}
        </div>
      ) : (
        <SectionTable
          columns={columns}
          rows={data?.items ?? []}
          rowKey={(r) => r.id}
          rowResource={(r) => ({
            kind: r.ref.kind,
            group: r.ref.group ?? '',
            namespace: r.ref.namespace ?? '',
            name: r.ref.name,
          })}
          onInspect={onInspect}
          inspected={inspected}
          empty={emptyWorkloadsMessage}
          minWidth={780}
        />
      )}

      {data && (data.offset > 0 || data.hasMore) && (
        <div className="flex items-center justify-between pt-1 text-xs text-theme-text-tertiary">
          <span>
            Showing {data.offset + 1}–{data.offset + data.items.length} of {data.total}
          </span>
          <div className="flex items-center gap-2">
            <button
              type="button"
              disabled={data.offset === 0}
              onClick={() => setOffset(Math.max(0, data.offset - PAGE_SIZE))}
              className="btn-secondary px-3 py-1 text-xs font-medium disabled:opacity-40"
            >
              Previous
            </button>
            <button
              type="button"
              disabled={!data.hasMore}
              onClick={() => setOffset(data.offset + PAGE_SIZE)}
              className="btn-secondary px-3 py-1 text-xs font-medium disabled:opacity-40"
            >
              Next
            </button>
          </div>
        </div>
      )}
    </ScreenBody>
  )
}
