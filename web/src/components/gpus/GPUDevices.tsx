import { useMemo, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { Badge, RadarUpgradeNote, SearchBox, Tooltip, formatUpdatedAgo } from '@skyhook-io/k8s-ui'
import { getApiBase } from '../../api/config'
import { useGPUDevices, useGPUFleetTelemetry, type GPUDeviceRow } from '../../api/gpus'
import { RadarFeatureUnsupportedError } from '../../api/radarFeatures'
import type { SelectedResource } from '../../types'
import { INCOMPLETE_COVERAGE_STATES, coverageLabel } from '../workspace/coverage'
import {
  BreakText,
  FilterChips,
  Notice,
  RefreshFailedNotice,
  ScreenBody,
  SectionTable,
  Sub,
  type TableColumn,
} from '../workspace/layout'
import {
  DeviceHealthDot,
  GPUUndiscoveredState,
  ListSkeleton,
  LoadErrorState,
  OffsetPager,
  SharingBadge,
  UnitQuantityCell,
  pageRangeText,
  useRetriableLoadError,
} from './shared'
import { GPUDeviceRowActions, useGPUDeviceActionDialog, type StartDeviceAction } from './GPUDeviceRowActions'
import { ComputeCell, MemoryCell, deviceTelemetryCell, useTelemetrySort, type TelemetrySort } from './telemetryCells'

const PAGE_SIZE = 50

export interface GPUDevicesProps {
  onInspect: (resource: SelectedResource) => void
  inspected: SelectedResource | null
}

// The review dialog lives outside the list, so it stays mounted, with its
// state, when the list swaps to its empty or undiscovered screen.
export function GPUDevices(props: GPUDevicesProps) {
  const rowActions = useGPUDeviceActionDialog()
  return (
    <>
      <GPUDevicesList {...props} onStartAction={rowActions.start} />
      {rowActions.dialog}
    </>
  )
}

function GPUDevicesList({ onInspect, inspected, onStartAction }: GPUDevicesProps & { onStartAction: StartDeviceAction }) {
  const [params, setParams] = useSearchParams()
  const classFilter = params.get('class') ?? ''
  const search = params.get('q') ?? ''
  const [offsetState, setOffset] = useState(0)
  const filterKey = `${classFilter}\0${search}`
  const [prevFilterKey, setPrevFilterKey] = useState(filterKey)
  let offset = offsetState
  if (prevFilterKey !== filterKey) {
    setPrevFilterKey(filterKey)
    setOffset(0)
    offset = 0
  }

  const setSearch = (nextSearch: string) => {
    const next = new URLSearchParams(params)
    if (nextSearch) {
      next.set('q', nextSearch)
    } else {
      next.delete('q')
    }
    setParams(next, { replace: true })
  }

  const telemetry = useGPUFleetTelemetry([], { nodesOnly: true })
  const showTelemetry = telemetry.supported
  const [picked, pickSort] = useState<TelemetrySort | null>(null)
  const query = useGPUDevices({
    classId: classFilter || undefined,
    q: search || undefined,
    sort: telemetry.sortsLists ? picked ?? undefined : undefined,
    limit: PAGE_SIZE,
    offset,
  })
  const telemetrySort = useTelemetrySort(picked, telemetry, query, (sort) => {
    pickSort(sort)
    setOffset(0)
  })

  const clearClassFilter = () => {
    const next = new URLSearchParams(params)
    next.delete('class')
    setParams(next, { replace: true })
    setOffset(0)
  }

  const data = query.data
  const nodesState = data?.coverage.nodes?.state
  const slicesState = data?.coverage.resourceSlices?.state
  const podsState = data?.coverage.pods?.state
  const nodesDenied = nodesState === 'denied'
  const slicesReadable = slicesState === 'full' || slicesState === 'partial'
  const nodesIncomplete = Boolean(nodesState && INCOMPLETE_COVERAGE_STATES.has(nodesState))
  const slicesIncomplete = Boolean(slicesState && INCOMPLETE_COVERAGE_STATES.has(slicesState))
  const podsIncomplete = Boolean(podsState && INCOMPLETE_COVERAGE_STATES.has(podsState))
  const inventorySyncing =
    nodesState === 'syncing' ||
    slicesState === 'syncing' ||
    (nodesDenied && podsState === 'syncing')
  const inventoryIncomplete =
    nodesIncomplete || slicesIncomplete || (nodesDenied && podsIncomplete)
  const hasFilters = Boolean(classFilter || search)

  const activeClass = useMemo(
    () => data?.classes.find((c) => c.id === classFilter),
    [data?.classes, classFilter],
  )

  const grouped = useMemo(() => {
    const items = data?.items ?? []
    const groups = new Map<
      string,
      {
        classId: string
        product: string
        resourceKey: string
        sharing: GPUDeviceRow['sharing']
        sharingFactor?: number
        migProfile?: string
        rows: GPUDeviceRow[]
      }
    >()
    for (const row of items) {
      let g = groups.get(row.classId)
      if (!g) {
        g = {
          classId: row.classId,
          product: row.product,
          resourceKey: row.resourceKey,
          sharing: row.sharing,
          sharingFactor: row.sharingFactor,
          migProfile: row.migProfile,
          rows: [],
        }
        groups.set(row.classId, g)
      }
      g.rows.push(row)
    }
    return [...groups.values()]
  }, [data?.items])

  const loadError = useRetriableLoadError(query, `${getApiBase()}\0${classFilter}\0${search}\0${offset}`)

  if (query.isError && !data && query.error instanceof RadarFeatureUnsupportedError) {
    return (
      <div className="flex min-h-0 flex-1 items-center justify-center p-6">
        <RadarUpgradeNote requirement={query.error.radarUpgrade} />
      </div>
    )
  }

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

  const columns: TableColumn<GPUDeviceRow>[] = [
    {
      header: 'Node / Pool',
      width: showTelemetry ? '21%' : '28%',
      cell: (row) => {
        const canInspectNode = !data?.nodeReadOnly && row.nodeAccessible && Boolean(row.nodeName)
        const canInspectSlice = !data?.sliceReadOnly && Boolean(row.sliceName)
        return (
          <div className="min-w-0">
            <BreakText
              value={row.nodeName || (row.poolName ? `Pool: ${row.poolName}` : row.id)}
              after="-"
              className="font-medium text-theme-text-primary"
            />
            <Sub>
              <span className="font-mono text-[11px] [overflow-wrap:anywhere]">{row.resourceKey}</span>
              {row.sliceName && (
                <>
                  <span className="mx-1 text-theme-text-tertiary">·</span>
                  {canInspectNode && canInspectSlice ? (
                    <Tooltip content={`Open ResourceSlice ${row.sliceName}`} wrapperClassName="max-w-full">
                      <button
                        type="button"
                        onClick={(e) => {
                          e.stopPropagation()
                          onInspect({
                            kind: 'ResourceSlice',
                            group: 'resource.k8s.io',
                            namespace: '',
                            name: row.sliceName!,
                          })
                        }}
                        className="min-w-0 max-w-full text-left font-mono text-[11px] text-accent hover:underline [overflow-wrap:anywhere]"
                      >
                        {row.sliceName}
                      </button>
                    </Tooltip>
                  ) : (
                    <span className="font-mono text-[11px] [overflow-wrap:anywhere]">{row.sliceName}</span>
                  )}
                </>
              )}
            </Sub>
          </div>
        )
      },
    },
    {
      header: (
        <Tooltip content="Allocatable for Node resources; advertised in the published ResourceSlice for DRA devices.">
          <span>Allocatable</span>
        </Tooltip>
      ),
      width: showTelemetry ? '13%' : '17%',
      cell: (row) => (
        <UnitQuantityCell
          fact={row.allocatable}
          unitLabel={row.unitLabel}
          title={
            row.poolDuplicate
              ? 'DRA pool declares duplicate device names in its winning generation — Kubernetes rejects allocation from that pool.'
              : row.poolIncomplete
                ? 'DRA pool publication is incomplete — Kubernetes withholds allocation until every slice in the pool publishes.'
                : row.unquantified
                  ? row.unit === 'mig_slice'
                    ? 'Dynamic DRA MIG placements can overlap on one physical GPU, so total allocatable MIG slices is not fixed.'
                    : 'Dynamic DRA partition placements can overlap on one physical GPU, so total allocatable devices is not fixed.'
                  : row.sharing === 'dra'
                    ? 'Total advertised DRA devices in this published ResourceSlice; claim eligibility depends on device taints and tolerations.'
                    : undefined
          }
        />
      ),
    },
    {
      header: 'Requested',
      width: showTelemetry ? '12%' : '17%',
      cell: (row) => <UnitQuantityCell fact={row.requested} unitLabel={row.unitLabel} />,
    },
    {
      header: 'Pods',
      width: showTelemetry ? '7%' : '11%',
      cell: (row) => <UnitQuantityCell fact={row.pods} />,
    },
    ...(showTelemetry
      ? [
          {
            header: 'Compute',
            sort: telemetrySort.column('compute'),
            width: '11%',
            cell: (row: GPUDeviceRow) => <ComputeCell cell={deviceTelemetryCell(row, telemetry)} />,
          },
          {
            header: 'GPU memory',
            sort: telemetrySort.column('memory'),
            width: '15%',
            cell: (row: GPUDeviceRow) => <MemoryCell cell={deviceTelemetryCell(row, telemetry)} />,
          },
        ]
      : []),
    {
      header: 'Status',
      width: showTelemetry ? '17%' : '23%',
      cell: (row) => {
        const draTainted = (row.taintedCount ?? 0) > 0
        const reducedCapacity = (row.notAllocatable ?? 0) > 0
        const isPoolRow = !row.nodeName && Boolean(row.poolName)
        const dotShowsPoolState = isPoolRow && !(row.issues.length > 0 || draTainted)
        return (
          <div className="flex flex-wrap items-center gap-1.5 leading-5">
            <DeviceHealthDot
              ready={row.nodeReady}
              unschedulable={row.unschedulable}
              pending={row.nodePending}
              hasIssues={row.issues.length > 0 || draTainted}
              nodeAccessible={row.nodeAccessible}
              isPool={isPoolRow}
              poolIncomplete={row.poolIncomplete}
              poolDuplicate={row.poolDuplicate}
            />
            {row.nodePending && row.unschedulable && (
              <Badge severity="warning" size="sm">
                Cordoned
              </Badge>
            )}
            {draTainted && (
              <Badge severity="warning" size="sm">
                {row.unquantified
                  ? `${row.taintedCount} tainted ${row.taintedCount === 1 ? 'placement' : 'placements'}`
                  : `${row.taintedCount} tainted`}
              </Badge>
            )}
            {reducedCapacity && (
              <Tooltip content="Node capacity minus allocatable for this class. May reflect device-plugin reserve, unready plugin, or reconfiguration — not by itself a Node readiness failure.">
                <span>
                  <Badge tone="note" size="sm">
                    {row.notAllocatable} not allocatable
                  </Badge>
                </span>
              </Tooltip>
            )}
            {row.poolDuplicate && !dotShowsPoolState && (
              <Tooltip content="DRA pool declares duplicate device names in its winning generation — Kubernetes rejects allocation from that pool until the duplicate names are resolved.">
                <span>
                  <Badge severity="warning" size="sm">
                    Duplicate device names
                  </Badge>
                </span>
              </Tooltip>
            )}
            {row.poolIncomplete && !row.poolDuplicate && !dotShowsPoolState && (
              <Tooltip content="DRA pool publication is incomplete — Kubernetes withholds allocation until every slice in the pool publishes.">
                <span>
                  <Badge tone="note" size="sm">
                    Pool publishing
                  </Badge>
                </span>
              </Tooltip>
            )}
            {row.issues.length > 0 && (
              <Badge severity="warning" size="sm">
                {row.issues.length} {row.issues.length === 1 ? 'issue' : 'issues'}
              </Badge>
            )}
          </div>
        )
      },
    },
    {
      header: <span className="sr-only">Actions</span>,
      width: '48px',
      className: 'px-2 text-right',
      cell: (row) => <GPUDeviceRowActions row={row} nodeReadOnly={Boolean(data?.nodeReadOnly)} onStart={onStartAction} />,
    },
  ]

  const chips = classFilter
    ? [{ label: `Class: ${activeClass?.product ?? classFilter}`, onClear: clearClassFilter }]
    : []

  return (
    <ScreenBody>
      <div className="flex flex-wrap items-baseline justify-between gap-2">
        <div>
          <h1 className="text-lg font-semibold text-theme-text-primary">GPU devices</h1>
          <div className="mt-0.5 text-xs text-theme-text-tertiary">
            Cluster-wide node inventory grouped by accelerator class, {telemetrySort.applied ? 'sorted within each class' : 'ordered problems first'}.
          </div>
        </div>
        {query.dataUpdatedAt > 0 && (
          <span className="text-xs text-theme-text-tertiary">
            Updated {formatUpdatedAgo(Date.now() - query.dataUpdatedAt)}
          </span>
        )}
      </div>

      <RefreshFailedNotice queries={[query, telemetry]} />

      {nodesDenied ? (
        <Notice>
          {slicesReadable
            ? "You can't list Nodes, so Node extended-resource supply is unknown. Showing readable DRA ResourceSlices and nodes your readable GPU Pods run on."
            : "You can't list Nodes, so supply is unknown. Showing nodes your readable GPU Pods run on from Pod placement."}
        </Notice>
      ) : nodesIncomplete && data ? (
        <Notice>
          Node visibility is limited ({coverageLabel(data.coverage.nodes)}); some GPU devices may
          not appear.
        </Notice>
      ) : null}

      {slicesIncomplete && data && (
        <Notice>
          DRA ResourceSlice visibility is limited ({coverageLabel(data.coverage.resourceSlices)});
          some DRA devices may not appear.
        </Notice>
      )}

      {nodesDenied && podsIncomplete && data && (
        <Notice>
          Pod visibility is limited ({coverageLabel(data.coverage.pods)}); nodes inferred from
          unread GPU Pods may not appear.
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
          shortcutId="gpu-devices-search"
          placeholder="Filter nodes, product, or key…"
          ariaLabel="Filter GPU devices"
          className="w-full max-w-xs"
        />
        <FilterChips chips={chips} />
        {data && data.total > 0 && data.items.length > 0 && (
          <span className="ml-auto text-xs text-theme-text-tertiary">
            {pageRangeText({ offset: data.offset, count: data.items.length, total: data.total })}
            {telemetrySort.unavailable && ' · not sorted, live readings are unavailable'}
          </span>
        )}
      </div>

      {loadError.showError ? (
        <LoadErrorState
          title="Could not load GPU devices"
          error={loadError.error}
          fallback="Unexpected error while reading GPU devices."
          retrying={loadError.retrying}
          paused={loadError.paused}
          onRetry={loadError.retry}
        />
      ) : query.isPending && !data ? (
        <ListSkeleton label="Loading GPU devices" />
      ) : grouped.length === 0 ? (
        <div className="rounded-xl border border-theme-border bg-theme-surface px-4 py-6 text-sm text-theme-text-tertiary">
          {data && data.offset > 0 && data.total > 0
            ? 'No GPU devices on this page.'
            : inventorySyncing
              ? 'GPU device inventory is still syncing — Nodes or DRA ResourceSlices are still being loaded or published.'
              : inventoryIncomplete
                ? hasFilters
                  ? 'No visible GPU devices match this filter; device inventory is incomplete with your current access.'
                  : 'GPU device inventory is unavailable or incomplete with your current access.'
                : hasFilters
                  ? 'No GPU devices match this filter.'
                  : 'No GPU devices detected in this cluster.'}
        </div>
      ) : (
        <div className="space-y-5">
          {grouped.map((group) => (
            <SectionTable
              key={group.classId}
              title={
                <span className="inline-flex flex-wrap items-center gap-2">
                  <span>{group.product}</span>
                  {group.sharing !== 'exclusive' && (
                    <SharingBadge
                      sharing={group.sharing}
                      sharingFactor={group.sharingFactor}
                      migProfile={group.migProfile}
                    />
                  )}
                </span>
              }
              subtitle={
                <span className="font-mono text-[11px]">
                  {group.resourceKey} · {formatDeviceGroupCount(group.rows)}
                </span>
              }
              columns={columns}
              rows={telemetrySort.order(group.rows, (row) => deviceTelemetryCell(row, telemetry))}
              rowKey={(r) => r.id}
              rowResource={(r) => {
                if (!data?.nodeReadOnly && r.nodeAccessible && r.nodeName) {
                  return { kind: 'Node', group: '', namespace: '', name: r.nodeName }
                }
                if (!data?.sliceReadOnly && r.sliceName) {
                  return { kind: 'ResourceSlice', group: 'resource.k8s.io', namespace: '', name: r.sliceName }
                }
                return null
              }}
              onInspect={onInspect}
              inspected={inspected}
              empty="No devices in this class."
              minWidth={showTelemetry ? 1000 : 720}
            />
          ))}
        </div>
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

function formatDeviceGroupCount(rows: GPUDeviceRow[]): string {
  const realNodes = new Set<string>()
  const pools = new Set<string>()
  for (const row of rows) {
    if (row.nodeName) {
      realNodes.add(row.nodeName)
    } else if (row.poolName) {
      pools.add(row.poolName)
    }
  }
  const parts: string[] = []
  if (realNodes.size > 0) {
    parts.push(`${realNodes.size} ${realNodes.size === 1 ? 'node' : 'nodes'}`)
  }
  if (pools.size > 0) {
    parts.push(`${pools.size} ${pools.size === 1 ? 'pool' : 'pools'}`)
  }
  if (parts.length === 0) {
    return `${rows.length} ${rows.length === 1 ? 'entry' : 'entries'}`
  }
  return parts.join(' · ')
}
