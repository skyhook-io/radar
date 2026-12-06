import { useState, type ReactNode } from 'react'
import { Badge, type BadgeSeverity } from '../ui/Badge'
import { Collapse, CollapseChevron, useDisclosure } from '../ui/Collapse'
import { TimeValue } from '../ui/ScheduleValue'
import { DiffLine } from '../shared/UnifiedDiff'
import { pluralize } from '../../utils/pluralize'
import { sveltosRolloutPosition, sveltosTargetKey, type SveltosClusterRef, type SveltosClusterSummary, type SveltosProfile, type SveltosTargetDelivery } from './sveltos'
import {
  groupSveltosPlans, readSveltosApplied, readSveltosPlan, sveltosPlanSummary,
  type SveltosClusterReport, type SveltosPlanEntry,
} from './sveltos-evidence'
import type { SveltosAppliedChart, SveltosAppliedGroup, SveltosAppliedResource, SveltosClusterConfiguration } from './sveltos-clusters'

/** A source the host read, or why it couldn't. */
export interface SveltosEvidenceSource<T> {
  index?: T
  loading?: boolean
  /** Why the read failed or was not attempted, in words for the user. */
  unavailable?: string
}

export interface SveltosTargetEvidenceSources {
  configurations?: SveltosEvidenceSource<ReadonlyMap<string, SveltosClusterConfiguration>>
  reports?: SveltosEvidenceSource<ReadonlyMap<string, ReadonlyMap<string, SveltosClusterReport>>>
}

const ACTION_TONE: Record<string, BadgeSeverity> = {
  Create: 'info', Install: 'info', Update: 'warning', 'Update Values': 'warning', Upgrade: 'warning',
  Delete: 'alert', Conflict: 'error', Error: 'error',
}

function Disclosure({ summary, children, defaultOpen = false }: { summary: ReactNode; children: ReactNode; defaultOpen?: boolean }) {
  const [open, setOpen] = useState(defaultOpen)
  const { panelId, buttonProps } = useDisclosure(open)
  return (
    <div>
      <button type="button" {...buttonProps} onClick={() => setOpen(value => !value)}
        className="flex items-center gap-1.5 text-xs text-theme-text-secondary hover:text-theme-text-primary">
        <CollapseChevron open={open} className="h-3.5 w-3.5" />
        {summary}
      </button>
      <Collapse open={open} id={panelId} mountLazily>
        <div className="pt-1.5 pl-5">{children}</div>
      </Collapse>
    </div>
  )
}

const objectName = (namespace: string | undefined, name: string) => [namespace, name].filter(Boolean).join('/')

function PlanEntry({ entry }: { entry: SveltosPlanEntry }) {
  const head = (
    <span className="flex min-w-0 items-center gap-2">
      <Badge severity={ACTION_TONE[entry.action] ?? 'neutral'} size="sm">{entry.action}</Badge>
      <span className="truncate text-theme-text-primary">{entry.kind} {objectName(entry.namespace, entry.name)}{entry.version ? ` · ${entry.version}` : ''}</span>
    </span>
  )
  if (entry.withheld) {
    return (
      <li className="space-y-0.5 pl-5">
        {head}
        <p className="italic text-theme-text-secondary">
          {entry.withheld === 'secret' ? 'Radar withholds this diff: it holds the contents of a Secret.'
            : 'Radar withholds this values diff: rendered Helm values can include data read from Secrets.'}
        </p>
      </li>
    )
  }
  const detail = entry.diff ? (
    <div className="overflow-x-auto rounded border border-theme-border bg-theme-base p-2 font-mono text-[11px]">
      {entry.diff.split('\n').map((line, index) => <DiffLine key={index} line={line} />)}
    </div>
  ) : entry.note ? <p className="whitespace-pre-wrap text-xs text-theme-text-secondary">{entry.note}</p> : undefined
  return <li>{detail ? <Disclosure summary={head}>{detail}</Disclosure> : <span className="pl-5">{head}</span>}</li>
}

/**
 * Optional host renderers for an applied object's or Helm release's name, so a
 * host that can reach the managed cluster (Radar Hub) can link it to the live
 * object there and show its health. Without them the name is plain text.
 */
export interface SveltosAppliedRenderers {
  renderAppliedResource?: (resource: SveltosAppliedResource, target: SveltosClusterRef) => ReactNode
  renderAppliedChart?: (chart: SveltosAppliedChart, target: SveltosClusterRef) => ReactNode
}

function AppliedList({ applied, target, renderAppliedResource, renderAppliedChart }: { applied: SveltosAppliedGroup; target: SveltosClusterRef } & SveltosAppliedRenderers) {
  return (
    <ul className="space-y-0.5 text-xs text-theme-text-secondary">
      {applied.charts.map(chart => (
        <li key={`chart/${chart.namespace}/${chart.releaseName}`}>
          Helm release {renderAppliedChart?.(chart, target) ?? <span className="text-theme-text-primary">{chart.namespace}/{chart.releaseName}</span>}
          {chart.chartVersion && ` · ${chart.chartVersion}`}{chart.repoURL && ` · ${chart.repoURL}`}
          {chart.lastAppliedTime && <> · applied <TimeValue timestamp={chart.lastAppliedTime} /></>}
        </li>
      ))}
      {applied.resources.map(resource => (
        <li key={`${resource.group ?? ''}/${resource.kind}/${resource.namespace ?? ''}/${resource.name}`}>
          {resource.kind} {renderAppliedResource?.(resource, target) ?? <span className="text-theme-text-primary">{objectName(resource.namespace, resource.name)}</span>}
          {resource.deploymentType === 'Local' && ' · on the management cluster'}
          {resource.lastAppliedTime && <> · applied <TimeValue timestamp={resource.lastAppliedTime} /></>}
        </li>
      ))}
    </ul>
  )
}

function appliedSummary(applied: SveltosAppliedGroup): string {
  return [
    applied.charts.length > 0 && pluralize(applied.charts.length, 'Helm release'),
    applied.resources.length > 0 && pluralize(applied.resources.length, 'object'),
  ].filter(Boolean).join(' · ') || 'nothing'
}

/**
 * What Radar knows about one target beyond its delivery state: where it is in
 * a staged rollout, a dry run's plan, and the objects the profile applied there.
 */
export function SveltosTargetEvidence({ profile, target, summary, sources, renderAppliedResource, renderAppliedChart }: {
  profile: SveltosProfile
  target: SveltosClusterRef
  summary?: SveltosClusterSummary
  sources: SveltosTargetEvidenceSources
} & SveltosAppliedRenderers) {
  const key = sveltosTargetKey(target)
  const dryRun = profile.spec?.syncMode === 'DryRun'
  const previous = !dryRun && sveltosRolloutPosition(profile, target, summary) === 'previous'
  const { configurations, reports } = sources
  const configuration = configurations?.index?.get(key)
  const applied = dryRun ? undefined : readSveltosApplied(configuration, profile)
  const report = profile.metadata.uid ? reports?.index?.get(profile.metadata.uid)?.get(key) : undefined
  const plan = dryRun && reports?.index ? readSveltosPlan(profile, report, target, summary) : undefined

  return (
    <div className="space-y-2 text-xs">
      {previous && (
        <p className="text-theme-text-secondary">
          Sveltos still has the previous profile spec for this cluster.
        </p>
      )}
      {dryRun && (
        reports?.unavailable ? <p className="text-theme-text-secondary">Dry-run plan unavailable: {reports.unavailable}</p>
          : reports?.loading ? <p className="text-theme-text-secondary">Reading the dry-run plan…</p>
          : plan && (
            <div className="space-y-1">
              <p className="font-medium text-theme-text-primary">
                Dry-run plan: {sveltosPlanSummary(plan)}
                {plan.pending.length > 0 && <span className="font-normal text-theme-text-secondary"> · Sveltos hasn't reported {plan.pending.join(' and ')} for this cluster yet</span>}
              </p>
              {plan.entries.length > 0 && <ul className="space-y-1">{plan.entries.map((entry, index) => <PlanEntry key={index} entry={entry} />)}</ul>}
            </div>
          )
      )}
      {!dryRun && (
        configurations?.unavailable ? <p className="text-theme-text-secondary">Applied objects unavailable: {configurations.unavailable}</p>
          : configurations?.loading ? <p className="text-theme-text-secondary">Reading applied objects…</p>
          : applied && (applied.resources.length > 0 || applied.charts.length > 0) && (
            <Disclosure summary={<>Applied: {appliedSummary(applied)}</>}><AppliedList applied={applied} target={target} renderAppliedResource={renderAppliedResource} renderAppliedChart={renderAppliedChart} /></Disclosure>
          )
      )}
    </div>
  )
}

/** Groups the visible dry-run evidence across a fleet. */
export function SveltosPlanOverview({ profile, targets, reportsForTarget }: {
  profile: SveltosProfile
  targets: readonly Pick<SveltosTargetDelivery, 'ref' | 'summary'>[]
  reportsForTarget: (target: SveltosClusterRef) => SveltosTargetEvidenceSources['reports']
}) {
  const uid = profile.metadata.uid
  if (profile.spec?.syncMode !== 'DryRun' || targets.length < 2 || !uid) return null
  const plans = targets.flatMap(({ ref, summary }) => {
    const reports = reportsForTarget(ref)
    if (!reports?.index || reports.loading || reports.unavailable) return []
    const report = reports.index.get(uid)?.get(sveltosTargetKey(ref))
    return [{ target: ref, plan: readSveltosPlan(profile, report, ref, summary) }]
  })
  const groups = groupSveltosPlans(plans)
  const unavailable = targets.length - plans.length
  const samePlan = plans.length > 1 && groups.length === 1 && groups[0].plan.pending.length === 0 && groups[0].plan.entries.length > 0
  const names = (refs: SveltosClusterRef[]) => refs.length <= 3 ? refs.map(ref => ref.name).join(', ')
    : `${refs.slice(0, 3).map(ref => ref.name).join(', ')} and ${refs.length - 3} more`
  return (
    <div className="space-y-1 rounded-lg border border-theme-border bg-theme-surface px-3 py-2 text-xs">
      {groups.length > 0 && (
        <>
          <p className="font-medium text-theme-text-primary">
            {samePlan ? `Same reported plan on ${unavailable === 0 ? 'all ' : ''}${plans.length} clusters` : `Dry-run plans for ${pluralize(plans.length, 'cluster')}`}
          </p>
          <ul className="space-y-0.5 text-theme-text-secondary">
            {groups.map(({ plan, targets: refs }, index) => (
              <li key={index}>
                <span className="text-theme-text-primary">{sveltosPlanSummary(plan)}</span> on {pluralize(refs.length, 'cluster')}: {names(refs)}
                {refs.length > 1 && plan.entries.some(entry => entry.withheld) && (
                  <p>Radar skipped withheld diffs in this comparison. Plans may differ across these clusters.</p>
                )}
              </li>
            ))}
          </ul>
        </>
      )}
      {unavailable > 0 && <p className="text-theme-text-secondary">Plan unavailable for {pluralize(unavailable, 'cluster')}</p>}
    </div>
  )
}
