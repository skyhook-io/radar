import { useMemo, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { Badge, SearchBox, formatUpdatedAgo } from '@skyhook-io/k8s-ui'
import { useGPUDevices, type GPUDeviceRow } from '../../api/gpus'
import type { SelectedResource } from '../../types'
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
  ListSkeleton,
  LoadErrorState,
  OffsetPager,
  SharingBadge,
  UnitQuantityCell,
  pageRangeText,
} from './shared'

const PAGE_SIZE = 50

export interface GPUDevicesProps {
  onInspect: (resource: SelectedResource) => void
  inspected: SelectedResource | null
}

export function GPUDevices({ onInspect, inspected }: GPUDevicesProps) {
  const [params, setParams] = useSearchParams()
  const classFilter = params.get('class') ?? ''
  const [search, setSearch] = useState('')
  const [offsetState, setOffset] = useState(0)
  const [prevClassFilter, setPrevClassFilter] = useState(classFilter)
  let offset = offsetState
  if (prevClassFilter !== classFilter) {
    setPrevClassFilter(classFilter)
    setOffset(0)
    offset = 0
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
  const nodesDenied = data?.coverage.nodes?.state === 'denied'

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

  const hasListControlsState = Boolean(search || classFilter || offset > 0)

  if (query.isError && !data && !hasListControlsState) {
    return (
      <LoadErrorState
        title="Could not load GPU devices"
        error={query.error}
        fallback="Unexpected error while reading GPU devices."
        onRetry={() => query.refetch()}
      />
    )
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
      cell: (row) => <UnitQuantityCell fact={row.allocatable} unitLabel={row.unitLabel} />,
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
      cell: (row) => (
        <div className="flex flex-wrap items-center gap-1.5">
          <DeviceHealthDot
            ready={row.nodeReady}
            unschedulable={row.unschedulable}
            hasIssues={row.issues.length > 0}
            nodeAccessible={row.nodeAccessible}
            isPool={!row.nodeName && Boolean(row.poolName)}
          />
          {row.issues.length > 0 && (
            <Badge severity="warning" size="sm">
              {row.issues.length} {row.issues.length === 1 ? 'issue' : 'issues'}
            </Badge>
          )}
        </div>
      ),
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

      {nodesDenied && (
        <Notice>
          You can&apos;t list Nodes, so supply is unknown. Showing nodes your readable GPU Pods run
          on from Pod placement.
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
        {data && data.total > 0 && (
          <span className="ml-auto text-xs text-theme-text-tertiary">
            {pageRangeText({ offset: data.offset, count: data.items.length, total: data.total })}
          </span>
        )}
      </div>

      {query.isError && !data ? (
        <LoadErrorState
          title="Could not load GPU devices"
          error={query.error}
          fallback="Unexpected error while reading GPU devices."
          onRetry={() => query.refetch()}
        />
      ) : query.isPending && !data ? (
        <ListSkeleton />
      ) : grouped.length === 0 ? (
        <div className="rounded-xl border border-theme-border bg-theme-surface px-4 py-6 text-sm text-theme-text-tertiary">
          {data && data.offset > 0 && data.total > 0
            ? 'No GPU devices on this page.'
            : 'No GPU devices match this filter.'}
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
                r.nodeAccessible && r.nodeName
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

      {(data || offset > 0) && (
        <OffsetPager
          offset={data?.offset ?? offset}
          count={data?.items.length}
          total={data?.total}
          hasMore={data?.hasMore ?? false}
          pageSize={PAGE_SIZE}
          onOffset={setOffset}
        />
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
