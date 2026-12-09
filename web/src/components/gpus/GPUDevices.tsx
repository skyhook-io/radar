import { useEffect, useMemo, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { Cpu, Search, X } from 'lucide-react'
import { Badge, RadarUpgradeNote, Tooltip, formatUpdatedAgo } from '@skyhook-io/k8s-ui'
import { useGPUDevices, type GPUDeviceRow } from '../../api/gpus'
import { RadarFeatureUnsupportedError } from '../../api/radarFeatures'
import type { SelectedResource } from '../../types'
import { INCOMPLETE_COVERAGE_STATES, coverageLabel } from '../workspace/coverage'
import {
  BreakText,
  FilterChips,
  Notice,
  RefreshFailedNotice,
  ScreenBody,
  ScreenEmptyState,
  SectionTable,
  Sub,
  type TableColumn,
} from '../workspace/layout'
import { DeviceHealthDot, GPUUndiscoveredState, SharingBadge, UnitQuantityCell } from './shared'

const PAGE_SIZE = 50

export interface GPUDevicesProps {
  onInspect: (resource: SelectedResource) => void
  inspected: SelectedResource | null
}

export function GPUDevices({ onInspect, inspected }: GPUDevicesProps) {
  const [params, setParams] = useSearchParams()
  const classFilter = params.get('class') ?? ''
  const search = params.get('q') ?? ''
  const [offset, setOffset] = useState(0)

  useEffect(() => {
    setOffset(0)
  }, [classFilter, search])

  const setSearch = (nextSearch: string) => {
    const next = new URLSearchParams(params)
    if (nextSearch) {
      next.set('q', nextSearch)
    } else {
      next.delete('q')
    }
    setParams(next, { replace: true })
  }

  const query = useGPUDevices({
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
        title="Could not load GPU devices"
        detail={
          query.error instanceof Error
            ? query.error.message
            : 'Unexpected error while reading GPU devices.'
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

  if (data && data.discovered === false) {
    return <GPUUndiscoveredState coverage={data.coverage} />
  }

  const columns: TableColumn<GPUDeviceRow>[] = [
    {
      header: 'Node / Pool',
      width: '30%',
      cell: (row) => (
        <div className="min-w-0">
          <BreakText
            value={row.nodeName || (row.poolName ? `Pool: ${row.poolName}` : row.id)}
            after="-"
            className="font-medium text-theme-text-primary"
          />
          <Sub>
            <span className="font-mono text-[11px]">{row.resourceKey}</span>
          </Sub>
        </div>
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
            row.poolIncomplete
              ? 'DRA pool publication is incomplete — Kubernetes withholds allocation until every slice in the pool publishes.'
              : row.unquantified
                ? 'Dynamic DRA MIG placements can overlap on one physical GPU, so total allocatable MIG slices is not fixed.'
                : undefined
          }
        />
      ),
    },
    {
      header: 'Requested',
      width: '18%',
      cell: (row) => <UnitQuantityCell fact={row.requested} unitLabel={row.unitLabel} />,
    },
    {
      header: 'Pods',
      width: '12%',
      cell: (row) => <UnitQuantityCell fact={row.pods} />,
    },
    {
      header: 'Status',
      width: '22%',
      cell: (row) => {
        const draTainted = row.sharing === 'dra' && (row.notAllocatable ?? 0) > 0
        const reducedCapacity = row.sharing !== 'dra' && (row.notAllocatable ?? 0) > 0
        return (
          <div className="flex flex-wrap items-center gap-1.5">
            <DeviceHealthDot
              ready={row.nodeReady}
              unschedulable={row.unschedulable}
              hasIssues={row.issues.length > 0 || draTainted}
              nodeAccessible={row.nodeAccessible}
              isPool={!row.nodeName && Boolean(row.poolName)}
              poolIncomplete={row.poolIncomplete}
            />
            {draTainted && (
              <Badge severity="warning" size="sm">
                {row.unquantified
                  ? `${row.notAllocatable} tainted ${row.notAllocatable === 1 ? 'placement' : 'placements'}`
                  : `${row.notAllocatable} tainted`}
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
            {row.poolIncomplete && (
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
            Cluster-wide node inventory grouped by accelerator class, ordered problems first.
          </div>
        </div>
        {query.dataUpdatedAt > 0 && (
          <span className="text-xs text-theme-text-tertiary">
            Updated {formatUpdatedAgo(Date.now() - query.dataUpdatedAt)}
          </span>
        )}
      </div>

      <RefreshFailedNotice queries={[query]} />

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
        <div className="relative w-full max-w-xs">
          <Search className="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-theme-text-tertiary" />
          <input
            type="text"
            value={search}
            onChange={(e) => {
              setSearch(e.target.value)
              setOffset(0)
            }}
            placeholder="Filter nodes, product, or key…"
            aria-label="Filter GPU devices"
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
      ) : grouped.length === 0 ? (
        <div className="rounded-xl border border-theme-border bg-theme-surface px-4 py-6 text-sm text-theme-text-tertiary">
          {inventorySyncing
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
              rows={group.rows}
              rowKey={(r) => r.id}
              rowResource={(r) =>
                !data?.nodeReadOnly && r.nodeAccessible && r.nodeName
                  ? { kind: 'Node', group: '', namespace: '', name: r.nodeName }
                  : null
              }
              onInspect={onInspect}
              inspected={inspected}
              empty="No devices in this class."
              minWidth={740}
            />
          ))}
        </div>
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

function formatDeviceGroupCount(rows: GPUDeviceRow[]): string {
  const realNodes = new Set<string>()
  let pools = 0
  for (const row of rows) {
    if (row.nodeName) {
      realNodes.add(row.nodeName)
    } else if (row.poolName) {
      pools++
    }
  }
  const parts: string[] = []
  if (realNodes.size > 0) {
    parts.push(`${realNodes.size} ${realNodes.size === 1 ? 'node' : 'nodes'}`)
  }
  if (pools > 0) {
    parts.push(`${pools} ${pools === 1 ? 'pool' : 'pools'}`)
  }
  if (parts.length === 0) {
    return `${rows.length} ${rows.length === 1 ? 'entry' : 'entries'}`
  }
  return parts.join(' · ')
}
