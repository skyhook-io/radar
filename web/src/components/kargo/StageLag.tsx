import { clsx } from 'clsx'
import { Badge, toneTextClass, type ResourceRef } from '@skyhook-io/k8s-ui'
import type { KargoFreightRefView, KargoStageView } from '../../api/kargo'
import { KARGO_GROUP } from './routes'
import { HELD_BEFORE, MOVED_OFF_NEWEST, freightLabel, lagTone, unreadUpstreamNote } from './presentation'

/** Why the newest version a stage's sources offer isn't there yet, per Warehouse it takes versions from. */
export function StageLag({ project, stage, onNavigate }: { project: string; stage: KargoStageView; onNavigate?: (ref: ResourceRef) => void }) {
  const multiOrigin = stage.whyNotHere.length > 1
  if (stage.whyNotHere.length === 0) return <span className="text-sm text-theme-text-tertiary">This stage doesn’t request any versions.</span>
  const version = (label: string, freight: KargoFreightRefView) => (
    <div className="flex flex-wrap items-center gap-1.5 text-xs text-theme-text-secondary">
      <span>{label}</span>
      <button type="button" className="text-accent-text hover:underline" onClick={() => onNavigate?.({ kind: 'Freight', group: KARGO_GROUP, namespace: project, name: freight.name })}>
        {freightLabel(freight)}
      </button>
      {freight.versions.map((v) => <Badge key={v} tone="structural" size="sm">{v}</Badge>)}
    </div>
  )
  return (
    <div className="space-y-2 text-sm">
      {stage.whyNotHere.map((lag) => (
        <div key={lag.origin} className="space-y-1">
          {multiOrigin && <div className="text-xs text-theme-text-tertiary">From {lag.origin}</div>}
          {lag.reason === HELD_BEFORE ? (
            <>
              <span className={toneTextClass(lagTone(lag))}>{MOVED_OFF_NEWEST}</span>
              <div className="break-words text-xs text-theme-text-secondary">{lag.message}</div>
            </>
          ) : lag.reason === 'nothingUpstream' ? (
            <span className={toneTextClass(lagTone(lag))}>{lag.message}</span>
          ) : lag.state === 'current' ? (
            lag.unreadUpstream?.length ? (
              <>
                <span className={toneTextClass('healthy')}>Already here, as far as Radar can see</span>
                <div className="break-words text-xs text-theme-text-secondary">{unreadUpstreamNote(lag.unreadUpstream)}</div>
              </>
            ) : (
              <span className={toneTextClass('healthy')}>Already here</span>
            )
          ) : (
            <>
              {lag.newest && version('Not here yet:', lag.newest)}
              <div className={clsx('break-words text-xs', toneTextClass(lagTone(lag)))}>
                {lag.state === 'unknown' ? `Why: unknown. ${lag.message}` : lag.message}
              </div>
              {lag.analysisRuns?.map((run) => (
                <button key={`${run.namespace}/${run.name}`} type="button" className="block text-xs text-accent-text hover:underline" onClick={() => onNavigate?.({ kind: 'AnalysisRun', group: 'argoproj.io', namespace: run.namespace, name: run.name })}>
                  Open analysis run
                </button>
              ))}
              {lag.ready && version('Can be promoted now:', lag.ready)}
            </>
          )}
        </div>
      ))}
    </div>
  )
}
