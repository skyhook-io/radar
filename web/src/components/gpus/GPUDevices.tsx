import { useMemo, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { Search, X } from 'lucide-react'
import { Badge, formatUpdatedAgo } from '@skyhook-io/k8s-ui'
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
import { DeviceHealthDot, SharingBadge, UnitQuantityCell } from './shared'

const PAGE_SIZE = 50

export interface GPUDevicesProps {
  onInspect: (resource: SelectedResource) => void
  inspected: SelectedResource | null
}

export function GPUDevices({ onInspect, inspected }: GPUDevicesProps) {
  const [params, setParams] = useSearchParams()
  const classFilter = params.get('class') ?? ''
  const [search, setSearch] = useState('')
  const [limit, setLimit] = useState(PAGE_SIZE)

  const query = useGPUDevices({
    classId: classFilter || undefined,
    q: search || undefined,
    limit,
    offset: 0,
  })

  const clearClassFilter = () => {
    const next = new URLSearchParams(params)
    next.delete('class')
    setParams(next, { replace: true })
    setLimit(PAGE_SIZE)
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

  const columns: TableColumn<GPUDeviceRow>[] = [
    {
      header: 'Node',
      width: '30%',
      cell: (row) => (
        <div className="min-w-0">
          <BreakText value={row.nodeName} after="-" className="font-medium text-theme-text-primary" />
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
      cell: (row) => <UnitQuantityCell fact={row.podCount} />,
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
        <div className="relative w-full max-w-xs">
          <Search className="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-theme-text-tertiary" />
          <input
            type="text"
            value={search}
            onChange={(e) => {
              setSearch(e.target.value)
              setLimit(PAGE_SIZE)
            }}
            placeholder="Filter nodes, product, or key…"
            aria-label="Filter GPU devices"
            className="w-full rounded-lg border border-theme-border bg-theme-surface py-1.5 pl-8 pr-7 text-sm text-theme-text-primary placeholder:text-theme-text-disabled focus:border-accent focus:outline-none"
          />
          {search && (
            <button
              type="button"
              onClick={() => setSearch('')}
              aria-label="Clear search"
              className="absolute right-2 top-1/2 -translate-y-1/2 rounded p-0.5 text-theme-text-tertiary hover:bg-theme-hover"
            >
              <X className="h-3.5 w-3.5" />
            </button>
          )}
        </div>
        <FilterChips chips={chips} />
        {data && (
          <span className="ml-auto text-xs text-theme-text-tertiary">
            Showing {data.items.length} of {data.total}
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
          No GPU devices match this filter.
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
                  {group.resourceKey} · {group.rows.length}{' '}
                  {group.rows.length === 1 ? 'node' : 'nodes'}
                </span>
              }
              columns={columns}
              rows={group.rows}
              rowKey={(r) => r.id}
              rowResource={(r) =>
                r.nodeAccessible ? { kind: 'Node', group: '', namespace: '', name: r.nodeName } : null
              }
              onInspect={onInspect}
              inspected={inspected}
              empty="No devices in this class."
              minWidth={740}
            />
          ))}
        </div>
      )}

      {data?.hasMore && (
        <div className="flex justify-center pt-1">
          <button
            type="button"
            onClick={() => setLimit((prev) => prev + PAGE_SIZE)}
            className="btn-secondary px-4 py-1.5 text-xs font-medium"
          >
            Load more devices ({data.total - data.items.length} remaining)
          </button>
        </div>
      )}
    </ScreenBody>
  )
}
