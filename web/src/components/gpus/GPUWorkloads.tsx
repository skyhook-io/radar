import { useMemo, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { Cpu } from 'lucide-react'
import {
  Badge,
  RadarUpgradeNote,
  StatusDot,
  SearchBox,
  Tooltip,
  TruncatedText,
  formatUpdatedAgo,
  pluralNoun,
  useDebouncedValue,
  type StatusTone,
} from '@skyhook-io/k8s-ui'
import { getApiBase } from '../../api/config'
import { useGPUFleetTelemetry, useGPUWorkloads, type GPUWorkloadRow } from '../../api/gpus'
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
import { GPUWorkloadRowActions, useGPUWorkloadActionDialog, type StartRowAction } from './GPUWorkloadRowActions'
import {
  GPUUndiscoveredState,
  ListSkeleton,
  LoadErrorState,
  OffsetPager,
  formatUnitNoun,
  pageRangeText,
  useRetriableLoadError,
} from './shared'
import { ComputeCell, MemoryCell, workloadTelemetryCell } from './telemetryCells'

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

// The review dialog lives outside the list, so it stays mounted, with its
// state, when the list swaps to its empty or undiscovered screen.
export function GPUWorkloads(props: GPUWorkloadsProps) {
  const rowActions = useGPUWorkloadActionDialog()
  return (
    <>
      <GPUWorkloadsList {...props} onStartAction={rowActions.start} />
      {rowActions.dialog}
    </>
  )
}

function GPUWorkloadsList({
  namespaces,
  onClearNamespaces,
  onInspect,
  inspected,
  onStartAction,
}: GPUWorkloadsProps & { onStartAction: StartRowAction }) {
  const [params, setParams] = useSearchParams()
  const classFilter = params.get('class') ?? ''
  const vclusterFilter = params.get('vcluster') ?? ''
  const localNamespace = (params.get('ns') ?? '').trim()
  const localScopeAll = !localNamespace && params.get('scope') === 'all'
  const [search, setSearch] = useState('')
  const debouncedSearch = useDebouncedValue(search, 250, (v) => v === '')
  const [offsetState, setOffset] = useState(0)

  const effectiveNamespaces = useMemo(
    () => (localNamespace ? [localNamespace] : localScopeAll ? [] : namespaces),
    [localNamespace, localScopeAll, namespaces],
  )

  const scopeKey = `${[...effectiveNamespaces].sort().join(',')}\0${classFilter}\0${vclusterFilter}`
  const [prevScopeKey, setPrevScopeKey] = useState(scopeKey)
  let offset = offsetState
  if (prevScopeKey !== scopeKey) {
    setPrevScopeKey(scopeKey)
    setOffset(0)
    offset = 0
  }

  const query = useGPUWorkloads({
    namespaces: effectiveNamespaces,
    classId: classFilter || undefined,
    vcluster: vclusterFilter || undefined,
    q: debouncedSearch.trim() || undefined,
    limit: PAGE_SIZE,
    offset,
  })
  const telemetry = useGPUFleetTelemetry(effectiveNamespaces)

  const clearClassFilter = () => {
    const next = new URLSearchParams(params)
    next.delete('class')
    setParams(next, { replace: true })
    setOffset(0)
  }

  const setVClusterFilter = (nextId: string) => {
    const next = new URLSearchParams(params)
    if (nextId) {
      next.set('vcluster', nextId)
    } else {
      next.delete('vcluster')
    }
    setParams(next, { replace: true })
    setOffset(0)
  }

  const clearVClusterFilter = () => setVClusterFilter('')

  const clearLocalScope = () => {
    const next = new URLSearchParams(params)
    next.delete('ns')
    next.delete('scope')
    setParams(next, { replace: true })
    setOffset(0)
  }

  const showAllNamespaces = () => {
    if (localNamespace) {
      const next = new URLSearchParams(params)
      next.delete('ns')
      if (namespaces.length > 0) {
        next.set('scope', 'all')
      }
      setParams(next, { replace: true })
      setOffset(0)
      return
    }
    onClearNamespaces()
  }

  const data = query.data
  const activeClass = useMemo(
    () => data?.classes.find((c) => c.id === classFilter),
    [data?.classes, classFilter],
  )
  // Server emits vclusters: [] on Radar versions supporting ?vcluster= filtering;
  // absence of the field indicates an older Radar backend that ignores ?vcluster=.
  const vclusterFilterSupported = data ? Array.isArray(data.vclusters) : true
  const rawVClusters = useMemo(() => data?.vclusters ?? [], [data?.vclusters])
  // Retain the last vCluster catalog for the same API base + namespace scope so
  // typing in SearchBox or switching filters does not unmount the dropdown.
  const catalogScopeKey = `${getApiBase()}\0${[...effectiveNamespaces].sort().join(',')}`
  const [cachedCatalog, setCachedCatalog] = useState<{ scope: string; items: typeof rawVClusters }>({
    scope: catalogScopeKey,
    items: [],
  })
  if (cachedCatalog.scope !== catalogScopeKey) {
    setCachedCatalog({ scope: catalogScopeKey, items: data?.vclusters ?? [] })
  } else if (data && Array.isArray(data.vclusters) && data.vclusters !== cachedCatalog.items) {
    setCachedCatalog({ scope: catalogScopeKey, items: data.vclusters })
  }
  const vclusters = useMemo(
    () =>
      data && Array.isArray(data.vclusters)
        ? rawVClusters
        : cachedCatalog.scope === catalogScopeKey
          ? cachedCatalog.items
          : [],
    [data, rawVClusters, cachedCatalog, catalogScopeKey],
  )
  const duplicateVClusterNames = useMemo(() => {
    const counts = new Map<string, number>()
    for (const vc of vclusters) {
      counts.set(vc.name, (counts.get(vc.name) ?? 0) + 1)
    }
    return new Set([...counts.entries()].filter(([, n]) => n > 1).map(([name]) => name))
  }, [vclusters])
  const formatVClusterLabel = (vc: { id?: string; name?: string; hostNamespace?: string }) => {
    if (!vc.name) return vc.id ?? ''
    if (vc.hostNamespace && duplicateVClusterNames.has(vc.name)) {
      return `${vc.name} (${vc.hostNamespace})`
    }
    return vc.name
  }
  const activeVCluster = useMemo(
    () => vclusters.find((vc) => vc.id === vclusterFilter),
    [vclusters, vclusterFilter],
  )
  const loadError = useRetriableLoadError(query, `${getApiBase()}\0${scopeKey}\0${search}\0${offset}`)
  if (query.isError && !data && query.error instanceof RadarFeatureUnsupportedError) {
    return (
      <div className="flex min-h-0 flex-1 items-center justify-center p-6">
        <RadarUpgradeNote requirement={query.error.radarUpgrade} />
      </div>
    )
  }
  const singleNamespacePicked = effectiveNamespaces.length === 1

  const showVClusterSelect = vclusterFilterSupported && (vclusters.length > 0 || Boolean(vclusterFilter))

  const chips = [
    ...(localNamespace
      ? [{ label: `Namespace: ${localNamespace}`, onClear: clearLocalScope }]
      : localScopeAll && namespaces.length > 0
        ? [{ label: 'Scope: All namespaces', onClear: clearLocalScope }]
        : namespaceChip(namespaces, onClearNamespaces)),
    ...(classFilter
      ? [{ label: `Class: ${activeClass?.product ?? classFilter}`, onClear: clearClassFilter }]
      : []),
    ...(vclusterFilter && vclusterFilterSupported && !showVClusterSelect
      ? [
          {
            label: `vCluster: ${activeVCluster ? formatVClusterLabel(activeVCluster) : vclusterFilter}`,
            onClear: clearVClusterFilter,
          },
        ]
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
      <ScreenBody>
        <RefreshFailedNotice queries={[query]} />
        <GPUUndiscoveredState
          coverage={data.coverage}
          unresolvedDemand={Boolean(data.unresolvedDemand)}
        />
      </ScreenBody>
    )
  }
  const claimsReadableForSelection =
    !claimsCoverage ||
    claimsCoverage.state === 'notInstalled' ||
    claimsCoverage.state === 'full' ||
    (claimsCoverage.state === 'partial' &&
      effectiveNamespaces.every(
        (ns) =>
          (claimsCoverage.allowedNamespaces?.includes(ns) ?? false) &&
          !claimsCoverage.deniedNamespaces?.includes(ns) &&
          !claimsCoverage.uncachedNamespaces?.includes(ns),
      ))
  const selectedNamespacesReadable =
    claimsReadableForSelection &&
    (podsCoverage?.state === 'full' ||
      (podsCoverage?.state === 'partial' &&
        effectiveNamespaces.every(
          (ns) =>
            (podsCoverage.allowedNamespaces?.includes(ns) ?? false) &&
            !podsCoverage.deniedNamespaces?.includes(ns) &&
            !podsCoverage.uncachedNamespaces?.includes(ns),
        )))

  if (
    data &&
    data.total === 0 &&
    effectiveNamespaces.length > 0 &&
    selectedNamespacesReadable &&
    !data.unresolvedDemand &&
    !search.trim() &&
    !classFilter &&
    !vclusterFilter
  ) {
    const nsText =
      effectiveNamespaces.length === 1
        ? `namespace ${effectiveNamespaces[0]}`
        : `namespaces ${effectiveNamespaces.join(', ')}`
    const detail =
      data.visibleTotal > 0
        ? `There ${data.visibleTotal === 1 ? 'is' : 'are'} ${data.visibleTotal} active GPU ${data.visibleTotal === 1 ? 'workload' : 'workloads'} observed in other readable namespaces. Hardware supply on the Overview stays cluster-wide.`
        : 'No active Pods are currently requesting GPUs in this namespace, and none were observed in other readable namespaces.'
    return (
      <ScreenBody>
        <RefreshFailedNotice queries={[query]} />
        <ScreenEmptyState
          icon={Cpu}
          title={`No GPU workloads in ${nsText}`}
          detail={detail}
          action={
            <button
              type="button"
              onClick={showAllNamespaces}
              className="btn-brand mt-4 px-4 py-2 text-sm font-medium"
            >
              Show all namespaces
            </button>
          }
        />
      </ScreenBody>
    )
  }

  const showTelemetry = telemetry.supported
  const columns: TableColumn<GPUWorkloadRow>[] = [
    {
      header: 'Workload',
      width: showTelemetry ? (singleNamespacePicked ? '36%' : '25%') : singleNamespacePicked ? '40%' : '26%',
      cell: (row) => {
        const tenantTarget =
          row.vcluster && !row.vcluster.mixed
            ? row.vcluster.tenantNamespace && row.vcluster.tenantName
              ? `${row.vcluster.tenantNamespace}/${row.vcluster.tenantName}`
              : row.vcluster.tenantNamespace
                ? `namespace ${row.vcluster.tenantNamespace}`
                : row.vcluster.tenantName ?? ''
            : ''
        return (
          <div className="min-w-0">
            <div className="flex items-center gap-1.5 min-w-0">
              <Badge kind={row.ref.kind} size="sm" className="shrink-0">
                {row.ref.kind}
              </Badge>
              <TruncatedText text={row.ref.name} className="min-w-0 font-medium text-theme-text-primary" />
            </div>
            {(row.vcluster?.mixed || row.vcluster?.name || tenantTarget) && (
              <div className="mt-1 flex flex-wrap items-center gap-x-1.5 gap-y-0.5 text-xs text-theme-text-tertiary">
                {row.vcluster?.mixed ? (
                  <span className="max-w-full rounded border border-theme-border bg-theme-elevated px-1.5 py-0.5 text-[11px] font-medium text-theme-text-secondary [overflow-wrap:anywhere]">
                    {row.vcluster.includesNonVCluster ? 'Mixed (vCluster + host)' : 'Mixed vClusters'}
                  </span>
                ) : row.vcluster?.name ? (
                  <button
                    type="button"
                    onClick={(e) => {
                      e.stopPropagation()
                      if (row.vcluster?.id) {
                        setVClusterFilter(row.vcluster.id)
                      }
                    }}
                    aria-label={`Filter by vCluster ${row.vcluster.hostNamespace ? `${row.vcluster.hostNamespace}/` : ''}${row.vcluster.name}`}
                    className="max-w-full rounded border border-theme-border bg-theme-elevated px-1.5 py-0.5 text-left text-[11px] font-medium text-theme-text-primary hover:bg-theme-hover [overflow-wrap:anywhere]"
                  >
                    vCluster: {formatVClusterLabel(row.vcluster)}
                  </button>
                ) : null}
                {tenantTarget && (
                  <span className="min-w-0 max-w-full font-mono text-[11px] text-theme-text-tertiary [overflow-wrap:anywhere]">
                    {tenantTarget}
                  </span>
                )}
              </div>
            )}
            {row.kaiQueue && (
              <Sub>KAI queue: {row.kaiQueue}</Sub>
            )}
            {row.issues.length > 0 && (
              <Sub>{row.issues[0].title}</Sub>
            )}
          </div>
        )
      },
    },
    ...(!singleNamespacePicked
      ? [
          {
            header: 'Namespace',
            width: showTelemetry ? '11%' : '14%',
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
      width: showTelemetry ? '14%' : '24%',
      cell: (row) => (
        <div className="space-y-0.5 leading-5">
          {row.requests.map((req) => {
            const unitText = formatUnitNoun(req.unitLabel, req.quantity)
            const keepUnitAtomic = !unitText.includes('/')
            return (
              <div
                key={req.id}
                className="font-mono text-xs text-theme-text-primary tabular-nums [overflow-wrap:anywhere]"
              >
                <span className={keepUnitAtomic ? 'whitespace-nowrap' : undefined}>
                  {req.quantity.toLocaleString()}{' '}
                  <span className="font-sans text-theme-text-secondary">{unitText}</span>
                </span>
                {req.product && (
                  <span className="ml-1.5 font-sans text-theme-text-tertiary">· {req.product}</span>
                )}
              </div>
            )
          })}
          {row.fractionalRequests?.map((frac) => (
            <div
              key={`${frac.provider}:${frac.label}`}
              className="font-mono text-xs text-theme-text-primary tabular-nums [overflow-wrap:anywhere]"
            >
              <div>{frac.label}</div>
              <div className="font-sans text-[11px] text-theme-text-tertiary">
                {frac.provider === 'kai' ? 'KAI request' : 'HAMi request'}
                {frac.pods > 1 ? ` (${frac.pods} pods)` : ''}
              </div>
            </div>
          ))}
        </div>
      ),
    },
    {
      header: 'Pods',
      width: showTelemetry ? '13%' : '16%',
      cell: (row) => (
        <div className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5 text-xs leading-5">
          <span className="inline-flex shrink-0 items-center gap-1.5 whitespace-nowrap">
            <StatusDot tone={workloadStatusTone(row.status)} size="sm" />
            <span className="font-mono text-theme-text-primary">
              {row.runningPods}/{row.podCount}
            </span>
          </span>
          <span className="whitespace-nowrap text-theme-text-tertiary">
            {row.pendingPods > 0
              ? `${row.pendingPods} pending`
              : row.unknownPods > 0
                ? `${row.unknownPods} unknown`
                : 'running'}
          </span>
        </div>
      ),
    },
    ...(showTelemetry
      ? [
          {
            header: 'Compute',
            width: '11%',
            cell: (row: GPUWorkloadRow) => <ComputeCell cell={workloadTelemetryCell(row, telemetry)} />,
          },
          {
            header: 'GPU memory',
            width: '14%',
            cell: (row: GPUWorkloadRow) => <MemoryCell cell={workloadTelemetryCell(row, telemetry)} />,
          },
        ]
      : []),
    {
      header: 'Nodes',
      width: showTelemetry ? '12%' : '20%',
      cell: (row) =>
        row.nodeCount === 0 ? (
          <span className="text-xs leading-5 text-theme-text-tertiary">Unscheduled</span>
        ) : (
          <div className="min-w-0 font-mono text-xs leading-5 text-theme-text-secondary">
            <TruncatedText text={row.nodes.join(', ')} />
            {row.nodeCount > row.nodes.length && (
              <Sub>
                +{row.nodeCount - row.nodes.length} more{' '}
                {pluralNoun(row.nodeCount - row.nodes.length, 'node')}
              </Sub>
            )}
          </div>
        ),
    },
    {
      header: <span className="sr-only">Actions</span>,
      width: '48px',
      className: 'px-2 text-right',
      cell: (row) => <GPUWorkloadRowActions row={row} onStart={onStartAction} />,
    },
  ]

  const podsIncomplete = Boolean(
    podsCoverage?.state && INCOMPLETE_COVERAGE_STATES.has(podsCoverage.state),
  )
  const claimsIncomplete = Boolean(
    claimsCoverage?.state && INCOMPLETE_COVERAGE_STATES.has(claimsCoverage.state),
  )
  const hasFilters = Boolean(search.trim() || classFilter || vclusterFilter)
  const emptyWorkloadsMessage =
    podsCoverage?.state === 'syncing' || claimsCoverage?.state === 'syncing'
      ? 'GPU workloads are still syncing — Pods or DRA ResourceClaims are still loading.'
      : podsIncomplete || claimsIncomplete
        ? hasFilters
          ? 'No visible GPU workloads match this filter; workload visibility is limited with your current access or cache scope.'
          : 'GPU workload visibility is unavailable or incomplete with your current access or cache scope.'
        : data?.unresolvedDemand
          ? 'No resolved GPU workloads match this filter yet; active Pods with unresolved DRA claims are present in this scope.'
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

      <RefreshFailedNotice queries={[query, telemetry]} />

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
          One or more active Pods in this scope reference unresolved DRA claims or DeviceClasses
          whose GPU device type is not yet resolved, so workload counts are lower bounds.
        </Notice>
      )}

      {vclusterFilter && !vclusterFilterSupported && (
        <Notice>
          <span>This Radar backend does not support vCluster filtering yet; showing all visible workloads. </span>
          <button
            type="button"
            onClick={() => setVClusterFilter('')}
            className="underline font-medium hover:text-theme-text-primary"
          >
            Clear filter
          </button>
        </Notice>
      )}

      <div className="flex flex-wrap items-center gap-2.5">
        <SearchBox
          value={search}
          onChange={(value) => {
            setSearch(value)
            setOffset(0)
          }}
          scope="resources"
          shortcutId="gpu-workloads-search"
          placeholder="Filter workloads…"
          ariaLabel="Filter GPU workloads"
          className="w-full max-w-xs"
        />
        {showVClusterSelect && (
          <Tooltip
            content={
              vclusterFilter
                ? `vCluster: ${activeVCluster ? formatVClusterLabel(activeVCluster) : vclusterFilter}`
                : 'Filter by vCluster'
            }
          >
            <select
              aria-label="Filter by vCluster"
              value={vclusterFilter}
              onChange={(e) => setVClusterFilter(e.target.value)}
              className="h-8 min-w-0 max-w-[220px] truncate rounded-md border border-theme-border bg-theme-surface px-2.5 text-xs text-theme-text-primary focus:border-accent focus:outline-none"
            >
              <option value="">All vClusters</option>
              {vclusters.map((vc) => (
                <option key={vc.id} value={vc.id}>
                  {formatVClusterLabel(vc)}
                </option>
              ))}
              {vclusterFilter && !activeVCluster && (
                <option value={vclusterFilter}>{vclusterFilter}</option>
              )}
            </select>
          </Tooltip>
        )}
        <FilterChips chips={chips} />
        {data && data.total > 0 && data.items.length > 0 && (
          <span className="ml-auto text-xs text-theme-text-tertiary">
            {pageRangeText({ offset: data.offset, count: data.items.length, total: data.total })}
          </span>
        )}
      </div>

      {loadError.showError ? (
        <LoadErrorState
          title="Could not load GPU workloads"
          error={loadError.error}
          fallback="Unexpected error while reading GPU workloads."
          retrying={loadError.retrying}
          paused={loadError.paused}
          onRetry={loadError.retry}
        />
      ) : query.isPending && !data ? (
        <ListSkeleton label="Loading GPU workloads" />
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
          empty={
            data && data.offset > 0 && data.total > 0
              ? 'No GPU workloads on this page.'
              : emptyWorkloadsMessage
          }
          minWidth={showTelemetry ? 960 : 720}
        />
      )}

      {(data || offset > 0) && (
        <OffsetPager
          offset={data?.offset ?? offset}
          count={data?.items.length}
          total={data?.total}
          hasMore={data?.hasMore ?? false}
          loading={query.isPending && !data}
          pageSize={PAGE_SIZE}
          onOffset={setOffset}
        />
      )}
    </ScreenBody>
  )
}
