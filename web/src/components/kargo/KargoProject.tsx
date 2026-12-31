import { useEffect, useRef, useState, type ReactNode } from 'react'
import type { UseQueryResult } from '@tanstack/react-query'
import { useSearchParams } from 'react-router-dom'
import { clsx } from 'clsx'
import { Workflow } from 'lucide-react'
import {
  Badge,
  PaneLoader,
  StatusDot,
  Tooltip,
  formatRelativeAgeTime,
  getFreightAlias,
  getFreightVersions,
  formatFreightVersion,
  getFreightStageRecords,
  prefersReducedMotion,
  sortFreightNewestFirst,
  toneTextClass,
  type HealthLevel,
  type KargoFreight,
} from '@skyhook-io/k8s-ui'
import { ToneBadge } from '@skyhook-io/k8s-ui/components/resources/renderers/KargoShared'
import type { SelectedResource } from '../../types'
import type { KargoFreightRefView, KargoProjectResponse, KargoStageView } from '../../api/kargo'
import { useMediaQuery } from '../../hooks/useMediaQuery'
import { Notice, RefreshFailedNotice, ScreenBody, ScreenEmptyState, SectionTable, Segments, Sub } from '../workspace/layout'
import { KARGO_GROUP, KARGO_STAGE_PARAM } from './routes'
import { KargoAttention } from './KargoAttention'
import { PipelineMap } from './PipelineMap'
import {
  failingSummary,
  failingWarehouses,
  freightUnreadNotice,
  groupKargoProblems,
  promotionTone,
  stageFailing,
  stageListRows,
  stageReady,
  stageSignals,
  stageSummary,
  unreadReason,
  warehouseError,
  warehouseStatus,
  type KargoProblemGroup,
} from './presentation'

type Inspect = (resource: SelectedResource) => void

const RECENT_FREIGHT = 10

const kargoRef = (kind: 'stages' | 'freights' | 'promotions' | 'warehouses', namespace: string, name: string): SelectedResource => ({ kind, group: KARGO_GROUP, namespace, name })

export function KargoProject({ query, onInspect, inspected, notice }: {
  query: Pick<UseQueryResult<KargoProjectResponse>, 'data' | 'error' | 'isLoading' | 'isFetching' | 'refetch' | 'isRefetchError' | 'dataUpdatedAt'>
  onInspect: Inspect
  inspected: SelectedResource | null
  /** Shown above everything else, such as why another project than the URL's is shown. */
  notice?: ReactNode
}) {
  const data = query.data
  if (!data && query.isLoading) return <PaneLoader label="Loading project…" className="flex-1" />
  if (!data) {
    return (
      <ScreenEmptyState
        icon={Workflow}
        title="Project unavailable"
        detail={query.error instanceof Error ? query.error.message : 'Radar could not load this Kargo project.'}
        action={
          <button type="button" onClick={() => void query.refetch()} disabled={query.isFetching} className="btn-secondary mt-3 px-3 py-1.5 text-sm">
            {query.isFetching ? 'Retrying…' : 'Retry'}
          </button>
        }
      />
    )
  }
  return (
    <ScreenBody>
      {notice}
      <RefreshFailedNotice queries={[query]} />
      <ReadNotices data={data} />
      <AttentionAndPipeline data={data} onInspect={onInspect} inspected={inspected} />
      <Warehouses data={data} onInspect={onInspect} inspected={inspected} />
      <RecentFreight data={data} onInspect={onInspect} inspected={inspected} />
    </ScreenBody>
  )
}

function ReadNotices({ data }: { data: KargoProjectResponse }) {
  const stages = data.coverage.stages?.state
  return (
    <>
      {stages !== 'full' && stages !== 'partial' && (
        <Notice>{unreadReason(data.coverage.stages, 'stages', data.name)}, so the pipeline can’t be shown.</Notice>
      )}
      {(stages === 'full' || stages === 'partial') && !data.freightRead && (
        <Notice>{freightUnreadNotice(data.coverage.freight, data.name)}</Notice>
      )}
    </>
  )
}

const CAUSE_PARAM = 'cause'
const pipelineSectionId = (project: string) => `kargo-pipeline-${project}`

/**
 * Needs attention and the pipeline share one selection: a cause chosen above
 * picks out its stages in the map or list below. It lives in the URL, so a
 * link can point someone at "these four stages".
 */
function AttentionAndPipeline({ data, onInspect, inspected }: { data: KargoProjectResponse; onInspect: Inspect; inspected: SelectedResource | null }) {
  const [params, setParams] = useSearchParams()
  const groups = groupKargoProblems(data.issues, data.stages, data.warehouses)
  const requested = params.get(CAUSE_PARAM)
  // A cause that's gone (fixed since the link was made) selects nothing.
  const selected = groups.find((g) => g.id === requested) ?? null
  const select = (id: string | null) => {
    setParams((p) => {
      const n = new URLSearchParams(p)
      if (id) n.set(CAUSE_PARAM, id)
      else n.delete(CAUSE_PARAM)
      return n
    }, { replace: true })
    // Picking a cause is a request to see its stages: bring the pipeline into view.
    if (id) requestAnimationFrame(() => document.getElementById(pipelineSectionId(data.name))?.scrollIntoView({ block: 'start', behavior: prefersReducedMotion() ? 'auto' : 'smooth' }))
  }
  return (
    <>
      <KargoAttention data={data} groups={groups} selected={selected?.id ?? null} onSelect={select} onInspect={onInspect} />
      <Pipeline data={data} onInspect={onInspect} inspected={inspected} selected={selected} onClearSelected={() => select(null)} />
    </>
  )
}

function SelectionBar({ group, onClear }: { group: KargoProblemGroup; onClear: () => void }) {
  const parts = [
    group.stages.length > 0 && `${group.stages.length} ${group.stages.length === 1 ? 'stage' : 'stages'}`,
    group.warehouses.length > 0 && `Warehouse ${group.warehouses.join(', ')}`,
    group.blocks.length > 0 && `${group.blocks.length} ${group.kind === 'warehouse' ? 'fed by it' : 'waiting on it'}`,
  ].filter(Boolean).join(', ')
  return (
    <div className="flex flex-wrap items-center gap-x-2 gap-y-1 rounded-lg border border-accent bg-theme-surface px-3 py-1.5 text-xs">
      <span className="text-theme-text-secondary">Showing</span>
      <span className="font-medium text-theme-text-primary">{group.title}</span>
      {parts && <span className="text-theme-text-tertiary">· {parts}</span>}
      <button type="button" onClick={onClear} className="ml-auto text-accent-text hover:underline">Show everything</button>
    </div>
  )
}

const stageRowId = (project: string, stage: string) => `kargo-stage-${project}-${stage}`

/** Scrolls the URL's Stage (?stage=) row into view and flashes it, once per project and Stage, not on every refetch. */
function useFocusedStageRow(data: KargoProjectResponse, active: boolean): string | undefined {
  const [params] = useSearchParams()
  const requested = params.get(KARGO_STAGE_PARAM)
  const present = active && !!requested && data.stages.some((s) => s.name === requested)
  const handled = useRef<string | null>(null)
  const [flashing, setFlashing] = useState<string>()
  useEffect(() => {
    const key = present ? `${data.name}/${requested}` : null
    if (!key || !requested || handled.current === key) return
    handled.current = key
    document.getElementById(stageRowId(data.name, requested))?.scrollIntoView({ block: 'center', behavior: prefersReducedMotion() ? 'auto' : 'smooth' })
    setFlashing(requested)
  }, [data.name, requested, present])
  useEffect(() => {
    if (!flashing) return
    const timer = window.setTimeout(() => setFlashing(undefined), STAGE_FLASH_MS)
    return () => window.clearTimeout(timer)
  }, [flashing])
  return flashing
}

const STAGE_FLASH_MS = 1600
const VIEW_PARAM = 'view'
type PipelineViewMode = 'map' | 'list'
type ListFilter = 'all' | 'attention'

function Pipeline({ data, onInspect, inspected, selected, onClearSelected }: { data: KargoProjectResponse; onInspect: Inspect; inspected: SelectedResource | null; selected: KargoProblemGroup | null; onClearSelected: () => void }) {
  const [params, setParams] = useSearchParams()
  const narrow = useMediaQuery('(max-width: 900px)')
  const [layoutUnavailable, setLayoutUnavailable] = useState(false)
  const requested = params.get(VIEW_PARAM) === 'list' ? 'list' : params.get(VIEW_PARAM) === 'map' ? 'map' : undefined
  const mode: PipelineViewMode = layoutUnavailable || narrow ? 'list' : requested ?? 'map'
  const setMode = (next: PipelineViewMode) => setParams((p) => { const n = new URLSearchParams(p); n.set(VIEW_PARAM, next); return n }, { replace: true })
  const [filter, setFilter] = useState<ListFilter>('all')
  const failing = failingSummary(data.stages.filter(stageFailing).length, failingWarehouses(data.issues).length)
  const ready = data.stages.filter(stageReady).map((s) => s.name)
  const focusStage = params.get(KARGO_STAGE_PARAM) ?? undefined
  const flashing = useFocusedStageRow(data, mode === 'list')
  if (data.stages.length === 0) {
    if (data.coverage.stages?.state !== 'full' && data.coverage.stages?.state !== 'partial') return null
    return <section><h2 className="mb-2 text-sm font-semibold text-theme-text-primary">Pipeline</h2><div className="rounded-xl border border-theme-border bg-theme-surface px-4 py-5 text-sm text-theme-text-tertiary">This project has no stages yet.</div></section>
  }
  const openStage = (name: string) => onInspect(kargoRef('stages', data.name, name))
  const only = selected ? [...selected.stages, ...selected.blocks] : undefined
  return (
    <section id={pipelineSectionId(data.name)} className="scroll-mt-3 space-y-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-baseline gap-x-2.5">
          <h2 className="text-sm font-semibold text-theme-text-primary">Pipeline</h2>
          <span className="text-xs text-theme-text-tertiary">
            {data.stages.length} {data.stages.length === 1 ? 'stage' : 'stages'}{failing && <>, <span className={toneTextClass('unhealthy')}>{failing}</span></>}
            {ready.length > 0 && <>, <Tooltip content={ready.join(', ')}><span className="text-theme-text-primary">{ready.length} ready to promote</span></Tooltip></>}
          </span>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          {mode === 'list' && (
            <Segments<ListFilter>
              label="Which stages"
              value={filter}
              onChange={setFilter}
              options={[{ id: 'all', label: 'All', count: stageListRows(data.stages, 'all', only).length }, { id: 'attention', label: 'Needs attention', count: stageListRows(data.stages, 'attention', only).length }]}
            />
          )}
          {!narrow && !layoutUnavailable && (
            <Segments<PipelineViewMode> label="Pipeline view" value={mode} onChange={setMode} options={[{ id: 'map', label: 'Map' }, { id: 'list', label: 'List' }]} />
          )}
        </div>
      </div>
      {selected && <SelectionBar group={selected} onClear={onClearSelected} />}
      {layoutUnavailable && <Notice>The pipeline map couldn’t load, so stages are listed instead. Reloading the page usually brings it back.</Notice>}
      {mode === 'map' ? (
        <PipelineMap
          project={data.name}
          stages={data.stages}
          warehouses={data.warehouses}
          warehousesUnread={data.coverage.warehouses?.state === 'full' ? undefined : unreadReason(data.coverage.warehouses, 'warehouses', data.name)}
          focusStage={focusStage}
          selection={selected && only ? { id: selected.id, stages: only, warehouses: selected.warehouses } : undefined}
          onOpenStage={openStage}
          onOpenWarehouse={(name) => onInspect(kargoRef('warehouses', data.name, name))}
          onLayoutUnavailable={(unavailable) => { if (unavailable) setLayoutUnavailable(true) }}
        />
      ) : (
        <StageTable data={data} filter={filter} only={only} onInspect={onInspect} inspected={inspected} flashing={flashing} />
      )}
    </section>
  )
}

function StageTable({ data, filter, only, onInspect, inspected, flashing }: { data: KargoProjectResponse; filter: ListFilter; only?: string[]; onInspect: Inspect; inspected: SelectedResource | null; flashing?: string }) {
  const rows = stageListRows(data.stages, filter, only)
  const empty = !only
    ? 'No stage needs attention.'
    : stageListRows(data.stages, 'all', only).length === 0
      ? 'This cause is about a Warehouse, not a stage. It’s under Warehouses below.'
      : 'None of these stages needs attention.'
  // A column that reads "None" on every row says nothing; Argo CD apps show only when some stage records one.
  const anyApps = data.stages.some((s) => s.argoCDApps?.length)
  return (
    <SectionTable<KargoStageView>
      rows={rows}
      rowKey={(s) => s.name}
      rowResource={(s) => kargoRef('stages', data.name, s.name)}
      onInspect={onInspect}
      inspected={inspected}
      empty={empty}
      minWidth={anyApps ? 860 : 720}
      columns={[
        {
          header: 'Stage',
          width: '18%',
          cell: (s) => (
            <div id={stageRowId(data.name, s.name)} className={clsx('min-w-0', flashing === s.name && 'reach-flash')}>
              <div className="flex items-center gap-1.5 font-medium"><StatusDot tone={stageSummary(s).tone} />{s.name}</div>
              <Sub>{s.upstream?.length ? `After ${s.upstream.join(', ')}` : s.warehouses?.length ? `From ${s.warehouses.join(', ')}` : ' '}</Sub>
            </div>
          ),
        },
        {
          header: 'Version',
          width: '20%',
          cell: (s) => s.current.length === 0
            ? <span className="text-theme-text-tertiary">{s.controlFlow ? 'None of its own' : 'No version yet'}</span>
            : <div className="space-y-1.5">{s.current.map((f) => (
                <div key={f.origin + f.name} className="space-y-0.5">
                  {s.current.length > 1 && <Sub>From {f.origin}</Sub>}
                  <div className="text-sm">{f.alias ?? f.name.slice(0, 7)}</div>
                  <Versions versions={f.versions} />
                  <Since freight={f} unread={freightUnread(data)} />
                </div>
              ))}</div>,
        },
        { header: 'Status', cell: (s) => <StageStatus stage={s} /> },
        {
          header: 'Last promotion',
          width: '14%',
          cell: (s) => {
            const last = s.currentPromotion ?? s.lastPromotion
            if (!last) return <span className="text-theme-text-tertiary">None yet</span>
            return (
              <div>
                <ToneBadge tone={s.currentPromotion ? 'neutral' : promotionTone(last.phase)} size="sm">{s.currentPromotion ? 'Promoting now' : last.phase || 'Unknown'}</ToneBadge>
                {!s.currentPromotion && last.finishedAt && <Sub>{formatRelativeAgeTime(last.finishedAt)}</Sub>}
              </div>
            )
          },
        },
        ...(!anyApps ? [] : [{
          header: 'Argo CD apps',
          width: '16%',
          cell: (s: KargoStageView) => s.argoCDApps?.length
            ? <ul className="space-y-0.5">{s.argoCDApps.map((app) => (
                <li key={`${app.namespace}/${app.name}`}>
                  <LinkButton onClick={() => onInspect({ kind: 'applications', group: 'argoproj.io', namespace: app.namespace, name: app.name })} className="break-words font-mono text-xs [overflow-wrap:anywhere]">{app.name}</LinkButton>
                  {app.health && <Sub>{app.health}{app.sync ? `, ${app.sync}` : ''}</Sub>}
                </li>
              ))}</ul>
            : <span className="text-theme-text-tertiary">None recorded</span>,
        }]),
      ]}
    />
  )
}

/** A stage's problems, each on its own line, else what it is doing. */
function StageStatus({ stage }: { stage: KargoStageView }) {
  const signals = stageSignals(stage)
  if (signals.length === 0) {
    const summary = stageSummary(stage)
    return <ToneText tone={summary.tone} text={summary.text} detail={summary.detail} full={summary.full} />
  }
  return (
    <div className="space-y-1.5">
      {stage.currentPromotion && <ToneText tone="neutral" text="Promoting now" />}
      {signals.map((signal) => <ToneText key={signal.kind} tone={signal.tone} text={signal.label} detail={signal.detail} full={signal.full} />)}
    </div>
  )
}

function LinkButton({ onClick, children, className }: { onClick: () => void; children: ReactNode; className?: string }) {
  return (
    <button type="button" onClick={(e) => { e.stopPropagation(); onClick() }} className={clsx('text-left text-accent-text hover:underline', className)}>
      {children}
    </button>
  )
}

function Versions({ versions }: { versions: string[] }) {
  if (versions.length === 0) return <span className="text-theme-text-tertiary">No versions recorded</span>
  return (
    <span className="flex flex-wrap gap-1">
      {versions.map((v) => <Badge key={v} tone="structural" size="sm">{v}</Badge>)}
    </span>
  )
}

/** Why Freight-derived values are missing, when the project's Freight wasn't read. */
function freightUnread(data: KargoProjectResponse): string | undefined {
  return data.freightRead ? undefined : `${unreadReason(data.coverage.freight, 'Freight', data.name)}.`
}

function Since({ freight, unread }: { freight: KargoFreightRefView; unread?: string }) {
  if (freight.since) return <Sub>since {formatRelativeAgeTime(freight.since)}</Sub>
  return (
    <Tooltip content={unread ?? 'Kargo hasn’t recorded when this stage received it.'}>
      <span className="text-xs text-theme-text-tertiary">since unknown</span>
    </Tooltip>
  )
}

function ToneText({ tone, text, detail, full }: { tone: HealthLevel; text: string; detail?: string; full?: string }) {
  return (
    <div className="min-w-0">
      <ToneBadge tone={tone} size="sm">{text}</ToneBadge>
      {detail && <Tooltip content={full ?? detail}><div className="mt-0.5 line-clamp-3 break-words text-xs text-theme-text-secondary">{detail}</div></Tooltip>}
    </div>
  )
}

function Warehouses({ data, onInspect, inspected }: { data: KargoProjectResponse; onInspect: Inspect; inspected: SelectedResource | null }) {
  const read = data.coverage.warehouses?.state === 'full' || data.coverage.warehouses?.state === 'partial'
  return (
    <SectionTable
      title="Warehouses"
      subtitle="Where new versions come from"
      rows={data.warehouses}
      rowKey={(w) => w.name}
      rowResource={(w) => kargoRef('warehouses', data.name, w.name)}
      onInspect={onInspect}
      inspected={inspected}
      empty={read ? 'This project has no warehouses.' : `${unreadReason(data.coverage.warehouses, 'warehouses', data.name)}.`}
      minWidth={640}
      columns={[
        { header: 'Name', width: '22%', cell: (w) => <span className="font-medium">{w.name}</span> },
        {
          header: 'Status',
          width: '30%',
          cell: (w) => {
            const status = warehouseStatus(w)
            const error = warehouseError(w)
            return <ToneText tone={status.level} text={status.text} detail={error} />
          },
        },
        {
          header: 'Newest version',
          cell: (w) => w.latest
            ? <div><div className="text-sm">{w.latest.alias ?? w.latest.name.slice(0, 7)}</div><Versions versions={w.latest.versions} /></div>
            : data.freightRead
              ? <span className="text-theme-text-tertiary">None yet</span>
              : <Tooltip content={freightUnread(data)}><span className="text-theme-text-tertiary">Not shown</span></Tooltip>,
        },
        { header: 'Freight', width: '12%', cell: (w) => data.freightRead ? w.freightCount : <span className="text-theme-text-tertiary">Unknown</span> },
      ]}
    />
  )
}

function RecentFreight({ data, onInspect, inspected }: { data: KargoProjectResponse; onInspect: Inspect; inspected: SelectedResource | null }) {
  // A version some stage still holds stays listed however old it is.
  const held = new Set(data.stages.flatMap((s) => s.current.map((c) => c.name)))
  const newest = sortFreightNewestFirst(data.freight)
  const rows = newest.filter((f, i) => i < RECENT_FREIGHT || held.has(f.metadata?.name ?? ''))
  const hidden = data.freightTotal - rows.length
  const subtitle = hidden > 0 ? `Newest ${RECENT_FREIGHT} and any a stage still holds. ${hidden} older not listed` : 'Newest first'
  return (
    <SectionTable<KargoFreight>
      title="Recent Freight"
      subtitle={subtitle}
      rows={rows}
      rowKey={(f) => f.metadata?.name ?? ''}
      rowResource={(f) => kargoRef('freights', data.name, f.metadata?.name ?? '')}
      onInspect={onInspect}
      inspected={inspected}
      empty={data.freightRead ? 'No Freight in this project yet.' : `${unreadReason(data.coverage.freight, 'Freight', data.name)}.`}
      minWidth={680}
      columns={[
        { header: 'Name', width: '22%', cell: (f) => <span className="font-medium">{getFreightAlias(f) ?? f.metadata?.name?.slice(0, 7)}</span> },
        { header: 'Versions', cell: (f) => <Versions versions={getFreightVersions(f).map(formatFreightVersion)} /> },
        { header: 'From', width: '16%', cell: (f) => f.origin?.name ?? <span className="text-theme-text-tertiary">Unknown</span> },
        {
          header: 'In stages',
          width: '18%',
          cell: (f) => {
            const stages = getFreightStageRecords(f).currentlyIn.map((r) => r.stage)
            return stages.length ? stages.join(', ') : <span className="text-theme-text-tertiary">None</span>
          },
        },
        {
          header: 'Verified in',
          width: '18%',
          cell: (f) => {
            const stages = getFreightStageRecords(f).verifiedIn.map((r) => r.stage)
            return stages.length ? stages.join(', ') : <span className="text-theme-text-tertiary">None yet</span>
          },
        },
        { header: 'Found', width: '12%', cell: (f) => formatRelativeAgeTime(f.discoveredAt ?? f.metadata?.creationTimestamp) },
      ]}
    />
  )
}
