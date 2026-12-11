import { useState, type ReactNode } from 'react'
import { Badge, type BadgeSeverity } from '../ui/Badge'
import { Collapse, CollapseChevron, useDisclosure } from '../ui/Collapse'
import { TimeValue } from '../ui/ScheduleValue'
import { DiffLine } from '../shared/UnifiedDiff'
import { pluralize } from '../../utils/pluralize'
import type {
  SveltosAppliedChart,
  SveltosAppliedEvidence,
  SveltosAppliedResource,
  SveltosClusterRef,
  SveltosPlanEntry,
  SveltosPlanEvidence,
  SveltosPlanGroup,
  SveltosRolloutPosition,
} from './sveltos-display'

const ACTION_TONE: Record<string, BadgeSeverity> = {
  Create: 'info',
  Install: 'info',
  Update: 'warning',
  'Update Values': 'warning',
  Upgrade: 'warning',
  Delete: 'alert',
  Conflict: 'error',
  Error: 'error',
}

function Disclosure({ summary, children, defaultOpen = false }: { summary: ReactNode; children: ReactNode; defaultOpen?: boolean }) {
  const [open, setOpen] = useState(defaultOpen)
  const { panelId, buttonProps } = useDisclosure(open)
  return (
    <div>
      <button
        type="button"
        {...buttonProps}
        onClick={() => setOpen(value => !value)}
        className="flex items-center gap-1.5 text-xs text-theme-text-secondary hover:text-theme-text-primary"
      >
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
      <span className="truncate text-theme-text-primary">
        {entry.kind} {objectName(entry.namespace, entry.name)}{entry.version ? ` · ${entry.version}` : ''}
      </span>
    </span>
  )
  if (entry.withheld) {
    return (
      <li className="space-y-0.5 pl-5">
        {head}
        <p className="italic text-theme-text-secondary">
          {entry.withheld === 'secret'
            ? 'Radar withholds this diff: it holds the contents of a Secret.'
            : 'Radar withholds this values diff: rendered Helm values can include data read from Secrets.'}
        </p>
      </li>
    )
  }
  const detail = entry.diff ? (
    <div className="space-y-1">
      <div className="overflow-x-auto rounded border border-theme-border bg-theme-base p-2 font-mono text-[11px]">
        {entry.diff.split('\n').map((line, index) => <DiffLine key={index} line={line} />)}
      </div>
      {entry.diffTruncated && (
        <p className="text-xs text-theme-text-tertiary">Diff shortened to fit the response size limit.</p>
      )}
    </div>
  ) : entry.note ? (
    <p className="whitespace-pre-wrap text-xs text-theme-text-secondary">{entry.note}</p>
  ) : undefined
  return <li>{detail ? <Disclosure summary={head}>{detail}</Disclosure> : <span className="pl-5">{head}</span>}</li>
}

/**
 * Optional host renderers for an applied object's or Helm release's name, so a
 * host that can reach the managed cluster (Radar Hub) can link it to the live
 * object there and show its health, or OSS Radar can link local management-
 * cluster objects to its drawer. Without them the name is plain text.
 */
export interface SveltosAppliedRenderers {
  renderAppliedResource?: (resource: SveltosAppliedResource, target: SveltosClusterRef) => ReactNode
  renderAppliedChart?: (chart: SveltosAppliedChart, target: SveltosClusterRef) => ReactNode
}

export function SveltosAppliedList({
  resources = [],
  charts = [],
  target,
  renderAppliedResource,
  renderAppliedChart,
}: {
  resources?: readonly SveltosAppliedResource[]
  charts?: readonly SveltosAppliedChart[]
  target: SveltosClusterRef
} & SveltosAppliedRenderers) {
  return (
    <ul className="space-y-0.5 text-xs text-theme-text-secondary">
      {charts.map(chart => (
        <li key={`chart/${chart.releaseNamespace ?? ''}/${chart.releaseName}`}>
          Helm release {renderAppliedChart?.(chart, target) ?? <span className="text-theme-text-primary">{objectName(chart.releaseNamespace, chart.releaseName)}</span>}
          {chart.chartVersion && ` · ${chart.chartVersion}`}{chart.repoURL && ` · ${chart.repoURL}`}
          {chart.lastAppliedTime && <> · applied <TimeValue timestamp={chart.lastAppliedTime} /></>}
        </li>
      ))}
      {resources.map(resource => (
        <li key={`${resource.group ?? ''}/${resource.kind}/${resource.namespace ?? ''}/${resource.name}`}>
          {resource.kind} {renderAppliedResource?.(resource, target) ?? <span className="text-theme-text-primary">{objectName(resource.namespace, resource.name)}</span>}
          {resource.deploymentType === 'Local' && ' · on the management cluster'}
          {resource.lastAppliedTime && <> · applied <TimeValue timestamp={resource.lastAppliedTime} /></>}
        </li>
      ))}
    </ul>
  )
}

function appliedSummary(resourcesCount: number, chartsCount: number): string {
  return [
    chartsCount > 0 && pluralize(chartsCount, 'Helm release'),
    resourcesCount > 0 && pluralize(resourcesCount, 'object'),
  ].filter(Boolean).join(' · ') || 'nothing'
}

export interface SveltosTargetEvidenceProps extends SveltosAppliedRenderers {
  target: SveltosClusterRef
  dryRun: boolean
  rolloutPosition?: SveltosRolloutPosition
  applied?: SveltosAppliedEvidence
  plan?: SveltosPlanEvidence
  loading?: boolean
  error?: string
  unsupportedNote?: ReactNode
}

/**
 * Renders server-derived evidence for one target beyond its delivery state:
 * previous-spec rollout position, a redacted dry-run plan, or the objects the
 * profile applied on that cluster.
 */
export function SveltosTargetEvidence({
  target,
  dryRun,
  rolloutPosition,
  applied,
  plan,
  loading,
  error,
  unsupportedNote,
  renderAppliedResource,
  renderAppliedChart,
}: SveltosTargetEvidenceProps) {
  const previous = !dryRun && rolloutPosition === 'previous'
  const resources = applied?.resources ?? []
  const charts = applied?.charts ?? []
  const resourcesCount = applied?.resourcesTotal ?? resources.length
  const chartsCount = applied?.chartsTotal ?? charts.length
  const hasAppliedRows = resources.length > 0 || charts.length > 0
  const hasAppliedSummary = hasAppliedRows || resourcesCount > 0 || chartsCount > 0 || Boolean(applied?.truncated)
  const entries = plan?.entries ?? []
  const pending = plan?.pending ?? []
  const failed = plan?.failed ?? []

  return (
    <div className="space-y-2 text-xs">
      {previous && (
        <p className="text-theme-text-secondary">
          Sveltos still has the previous profile spec for this cluster.
        </p>
      )}
      {dryRun && (
        unsupportedNote ? (
          typeof unsupportedNote === 'string'
            ? <p className="text-theme-text-secondary">Dry-run plan unavailable: {unsupportedNote}</p>
            : unsupportedNote
        )
          : error ? <p className="text-theme-text-secondary">Dry-run plan unavailable: {error}</p>
          : plan?.unavailable ? <p className="text-theme-text-secondary">Dry-run plan unavailable: {plan.unavailable}</p>
          : loading && !plan ? <p className="text-theme-text-secondary">Reading the dry-run plan…</p>
          : plan && (
            <div className="space-y-1">
              <p className="font-medium text-theme-text-primary">
                Dry-run plan: {plan.summary}
                {pending.length > 0 && (
                  <span className="font-normal text-theme-text-secondary">
                    {' · '}Sveltos hasn't reported {pending.join(' and ')} for this cluster yet
                  </span>
                )}
              </p>
              {plan.detail === 'structure' && (
                <p className="text-theme-text-secondary">
                  Diffs need access to ClusterReports.
                </p>
              )}
              {plan.previous && (
                <p className="text-theme-text-secondary">
                  Plan was computed for a previous profile spec.
                </p>
              )}
              {!plan.previous && plan.mayPredateProfile && (
                <p className="text-theme-text-secondary">
                  Plan may predate the latest profile change.
                </p>
              )}
              {failed.length > 0 && (
                <p className="text-theme-text-secondary">
                  Plan may be partial: {failed.join(', ')} failed while computing the dry run.
                </p>
              )}
              {entries.length > 0 && (
                <ul className="space-y-1">
                  {entries.map((entry, index) => <PlanEntry key={index} entry={entry} />)}
                </ul>
              )}
              {plan.truncated && (
                <p className="text-theme-text-tertiary">Plan entries were shortened to fit the response size limit.</p>
              )}
            </div>
          )
      )}
      {!dryRun && (
        unsupportedNote ? (
          typeof unsupportedNote === 'string'
            ? <p className="text-theme-text-secondary">Applied objects unavailable: {unsupportedNote}</p>
            : unsupportedNote
        )
          : error ? <p className="text-theme-text-secondary">Applied objects unavailable: {error}</p>
          : applied?.unavailable ? <p className="text-theme-text-secondary">Applied objects unavailable: {applied.unavailable}</p>
          : loading && !applied ? <p className="text-theme-text-secondary">Reading applied objects…</p>
          : applied && hasAppliedRows ? (
            <Disclosure summary={<>Applied: {appliedSummary(resourcesCount, chartsCount)}</>}>
              <div className="space-y-1">
                <SveltosAppliedList
                  resources={resources}
                  charts={charts}
                  target={target}
                  renderAppliedResource={renderAppliedResource}
                  renderAppliedChart={renderAppliedChart}
                />
                {applied.truncated && (
                  <p className="text-theme-text-tertiary">Applied object list was shortened to fit the response size limit.</p>
                )}
              </div>
            </Disclosure>
          ) : applied && hasAppliedSummary && (
            <div className="space-y-0.5 text-theme-text-secondary">
              <p>Applied: {appliedSummary(resourcesCount, chartsCount)}</p>
              {applied.truncated && (
                <p className="text-theme-text-tertiary">Applied object list was shortened to fit the response size limit.</p>
              )}
            </div>
          )
      )}
    </div>
  )
}

export interface SveltosPlanOverviewProps {
  groups?: readonly SveltosPlanGroup[]
  omittedGroups?: number
  unavailableCount?: number
  loading?: boolean
  error?: string
  unsupportedNote?: ReactNode
  truncated?: boolean
}

/** Renders server-grouped dry-run plans across a fleet of targets. */
export function SveltosPlanOverview({
  groups = [],
  omittedGroups = 0,
  unavailableCount = 0,
  loading,
  error,
  unsupportedNote,
  truncated,
}: SveltosPlanOverviewProps) {
  if (unsupportedNote) {
    return (
      <div className="rounded-lg border border-theme-border bg-theme-surface px-3 py-2 text-xs text-theme-text-secondary">
        {typeof unsupportedNote === 'string' ? `Dry-run plan overview unavailable: ${unsupportedNote}` : unsupportedNote}
      </div>
    )
  }
  if (error) {
    return (
      <div className="rounded-lg border border-theme-border bg-theme-surface px-3 py-2 text-xs text-theme-text-secondary">
        Dry-run plan overview unavailable: {error}
      </div>
    )
  }
  if (loading && groups.length === 0 && unavailableCount === 0 && omittedGroups === 0) {
    return (
      <div className="rounded-lg border border-theme-border bg-theme-surface px-3 py-2 text-xs text-theme-text-secondary">
        Reading dry-run plans…
      </div>
    )
  }
  if (groups.length === 0 && unavailableCount === 0 && omittedGroups === 0) return null

  const groupTargetCount = (group: SveltosPlanGroup) => group.targetsTotal ?? group.targets.length
  const plannedCount = groups.reduce((sum, group) => sum + groupTargetCount(group), 0)
  const samePlan =
    plannedCount > 1 &&
    groups.length === 1 &&
    omittedGroups === 0 &&
    (groups[0].pending?.length ?? 0) === 0 &&
    (groups[0].entriesTotal ?? groups[0].entries?.length ?? 0) > 0
  const names = (refs: readonly SveltosClusterRef[]) =>
    refs.length <= 3
      ? refs.map(ref => ref.name).join(', ')
      : `${refs.slice(0, 3).map(ref => ref.name).join(', ')} and ${refs.length - 3} more`

  return (
    <div className="space-y-1 rounded-lg border border-theme-border bg-theme-surface px-3 py-2 text-xs">
      {groups.length > 0 && (
        <>
          <p className="font-medium text-theme-text-primary">
            {samePlan
              ? `Same reported plan on ${unavailableCount === 0 ? 'all ' : ''}${plannedCount} clusters`
              : `Dry-run plans for ${pluralize(plannedCount, 'cluster')}`}
          </p>
          <ul className="space-y-0.5 text-theme-text-secondary">
            {groups.map((group, index) => {
              const targetCount = groupTargetCount(group)
              return (
                <li key={group.hash || index}>
                  <span className="text-theme-text-primary">{group.summary}</span> on {pluralize(targetCount, 'cluster')}
                  {group.targets.length > 0 && `: ${names(group.targets)}`}
                  {group.detail === 'structure' && (
                    <p>
                      Diffs need access to ClusterReports.
                      {targetCount > 1 && ' Plans may differ across these clusters.'}
                    </p>
                  )}
                  {group.detail !== 'structure' && targetCount > 1 && (group.hasWithheld || group.entries?.some(entry => entry.withheld)) && (
                    <p>Radar skipped withheld diffs in this comparison. Plans may differ across these clusters.</p>
                  )}
                </li>
              )
            })}
          </ul>
        </>
      )}
      {omittedGroups > 0 && (
        <p className="text-theme-text-secondary">
          {pluralize(omittedGroups, 'additional plan group')} omitted to fit the response size limit.
        </p>
      )}
      {unavailableCount > 0 && (
        <p className="text-theme-text-secondary">Plan unavailable for {pluralize(unavailableCount, 'cluster')}</p>
      )}
      {truncated && (
        <p className="text-theme-text-tertiary">Some plan details were shortened to fit the response size limit.</p>
      )}
    </div>
  )
}
