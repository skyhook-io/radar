import { Fragment, useState, type ReactNode } from 'react'
import { clsx } from 'clsx'
import { FoldSection, Tooltip, toneTextClass } from '@skyhook-io/k8s-ui'
import type { KargoProjectResponse } from '../../api/kargo'
import type { SelectedResource } from '../../types'
import { KARGO_GROUP } from './routes'
import { VerificationOutput } from './VerificationOutput'
import { failedMetric, type KargoProblemGroup } from './presentation'

type Inspect = (resource: SelectedResource) => void

/** Causes shown before "Show N more": enough to see what's wrong, few enough that the pipeline stays on the first screen. */
export const ATTENTION_VISIBLE = 3

function NameLinks({ names, onOpen }: { names: string[]; onOpen: (name: string) => void }) {
  return (
    <>
      {names.map((name, i) => (
        <Fragment key={name}>
          {i > 0 && ', '}
          <button type="button" className="font-mono text-accent-text hover:underline" onClick={(e) => { e.stopPropagation(); onOpen(name) }}>{name}</button>
        </Fragment>
      ))}
    </>
  )
}

function CauseRow({ group, data, selected, onSelect, onInspect }: {
  group: KargoProblemGroup
  data: KargoProjectResponse
  selected: boolean
  onSelect: (id: string | null) => void
  onInspect: Inspect
}) {
  const openStage = (name: string) => onInspect({ kind: 'stages', group: KARGO_GROUP, namespace: data.name, name })
  const openWarehouse = (name: string) => onInspect({ kind: 'warehouses', group: KARGO_GROUP, namespace: data.name, name })
  const count = group.stages.length
  const firstVerification = group.kind === 'verification' ? data.stages.find((s) => s.name === group.stages[0])?.verification : undefined
  const firstRun = firstVerification?.analysisRun
  const cause: ReactNode = group.cause
    ? <Tooltip content={group.full ?? group.cause} wrapperClassName="block min-w-0"><span className="block truncate">{group.cause}</span></Tooltip>
    : null
  return (
    <li
      className={clsx(
        'rounded-lg border px-3 py-2 text-sm',
        selected ? 'border-accent bg-theme-hover' : 'border-theme-border bg-theme-surface',
      )}
    >
      <div className="flex min-w-0 items-start gap-3">
        <div className="min-w-0 flex-1">
          <div className={clsx('font-medium break-words', toneTextClass('unhealthy'))}>
            {group.title}
            {count > 1 && <span className="font-normal text-theme-text-secondary"> · {count} stages</span>}
          </div>
          <div className="mt-0.5 min-w-0 text-xs text-theme-text-secondary">
            {firstRun
              ? <VerificationOutput run={firstRun} metric={failedMetric(firstVerification?.message)} stage={count > 1 ? group.stages[0] : undefined} fallback={cause} compact onOpenJob={(ns, name) => onInspect({ kind: 'jobs', group: 'batch', namespace: ns, name })} />
              : cause}
          </div>
          <div className="mt-0.5 break-words text-xs text-theme-text-secondary">
            {group.stages.length > 0 && <><span className="text-theme-text-tertiary">{count === 1 ? 'Stage ' : 'Stages: '}</span><NameLinks names={group.stages} onOpen={openStage} /></>}
            {group.warehouses.length > 0 && <><span className="text-theme-text-tertiary">Warehouse </span><NameLinks names={group.warehouses} onOpen={openWarehouse} /></>}
            {group.blocks.length > 0 && (
              <>
                <span className="text-theme-text-tertiary">{' · '}{group.kind === 'warehouse' ? 'Feeds ' : 'Waiting on it: '}</span>
                <NameLinks names={group.blocks} onOpen={openStage} />
              </>
            )}
          </div>
          {group.full && group.full !== group.cause && (
            <FoldSection title={count > 1 ? 'Kargo’s message for the first stage' : 'Kargo’s message'} summary="" attention={false}>
              <div className="break-words text-xs text-theme-text-secondary">{group.full}</div>
            </FoldSection>
          )}
        </div>
        {(group.stages.length > 0 || group.warehouses.length > 0) && (
          <button
            type="button"
            aria-pressed={selected}
            onClick={() => onSelect(selected ? null : group.id)}
            className={clsx(
              'shrink-0 rounded-md border px-2 py-1 text-xs',
              selected ? 'border-accent text-accent-text' : 'border-theme-border text-theme-text-secondary hover:bg-theme-hover hover:text-theme-text-primary',
            )}
          >
            {selected ? 'Showing in pipeline' : 'Show in pipeline'}
          </button>
        )}
      </div>
    </li>
  )
}

/**
 * The project's Kargo findings, one row per cause: three stages whose git
 * clone fails the same way are one thing to fix, not three. A row selects its
 * stages in the pipeline below. The first few causes show; the rest fold, so
 * the pipeline stays on the first screen.
 */
export function KargoAttention({ data, groups, selected, onSelect, onInspect }: {
  data: KargoProjectResponse
  groups: KargoProblemGroup[]
  selected: string | null
  onSelect: (id: string | null) => void
  onInspect: Inspect
}) {
  const [showAll, setShowAll] = useState(false)
  if (data.coverage.stages?.state !== 'full' && data.coverage.stages?.state !== 'partial') return null
  const partial = data.coverage.stages?.state !== 'full'
  const stageCount = new Set(groups.flatMap((g) => g.stages)).size
  const warehouseCount = new Set(groups.flatMap((g) => g.warehouses)).size
  const selectedIndex = groups.findIndex((g) => g.id === selected)
  const visible = showAll || selectedIndex >= ATTENTION_VISIBLE ? groups : groups.slice(0, ATTENTION_VISIBLE)
  const hidden = groups.length - visible.length
  return (
    <section className="space-y-2">
      <h2 className="text-sm font-semibold text-theme-text-primary">
        Needs attention
        {groups.length > 0 && (
          <span className="font-normal text-theme-text-tertiary">
            {' '}· {groups.length} {groups.length === 1 ? 'cause' : 'causes'}
            {stageCount > 0 && `, ${stageCount} ${stageCount === 1 ? 'stage' : 'stages'}`}
            {warehouseCount > 0 && `, ${warehouseCount} ${warehouseCount === 1 ? 'warehouse' : 'warehouses'}`}
            {partial ? ' in what you can read' : ''}
          </span>
        )}
      </h2>
      {groups.length === 0 ? (
        <p className="text-sm text-theme-text-secondary">{partial ? 'Nothing needs attention in the stages you can read.' : 'Nothing needs attention.'}</p>
      ) : (
        <>
          <ul className="space-y-1.5">
            {visible.map((group) => (
              <CauseRow key={group.key} group={group} data={data} selected={group.id === selected} onSelect={onSelect} onInspect={onInspect} />
            ))}
          </ul>
          {(hidden > 0 || (showAll && groups.length > ATTENTION_VISIBLE)) && (
            <button type="button" onClick={() => setShowAll((v) => !v)} className="text-xs text-accent-text hover:underline">
              {hidden > 0 ? `Show ${hidden} more ${hidden === 1 ? 'cause' : 'causes'}` : 'Show fewer'}
            </button>
          )}
        </>
      )}
    </section>
  )
}
