import { Fragment, useState, type ReactNode } from 'react'
import { clsx } from 'clsx'
import { Badge, type BadgeSeverity } from '../ui/Badge'
import { Collapse, CollapseChevron, useDisclosure } from '../ui/Collapse'
import { TimeValue } from '../ui/ScheduleValue'
import { DiffLine } from '../shared/UnifiedDiff'
import { pluralize } from '../../utils/pluralize'
import {
  sveltosClusterKey,
  type SveltosAppliedChart,
  type SveltosAppliedEvidence,
  type SveltosAppliedResource,
  type SveltosRef,
  type SveltosPlanEntry,
  type SveltosPlan,
  type SveltosPlanGroup,
  type SveltosPlanWithheldContent,
  type SveltosPlanWithheldReason,
  type SveltosRolloutPosition,
  sveltosPageTruncated,
} from './sveltos-display'

const PLAN_SOURCE_LABEL: Record<string, string> = {
  helm: 'Helm',
  resources: 'Resources',
  kustomize: 'Kustomize',
}

function planWithheldCopy(reason: SveltosPlanWithheldReason, content?: SveltosPlanWithheldContent): string {
  switch (reason) {
    case 'secret_object':
      return 'Radar withholds this diff: it holds the contents of a Secret.'
    case 'helm_values':
      return 'Radar withholds this values diff: rendered Helm values can include data read from Secrets.'
    case 'secret_source_profile':
      return content === 'message'
        ? "Radar withholds this message: this profile deploys content read from a Secret, and you can't read its ClusterReports."
        : "Radar withholds this diff: this profile deploys content read from a Secret, and you can't read its ClusterReports."
    case 'owner_unresolved':
      return "Radar withholds this diff: it couldn't verify whether this profile reads from a Secret, so diffs need access to ClusterReports."
  }
}

export const PLAN_STRUCTURE_REASON_COPY = "Radar couldn't verify whether this profile reads from a Secret, so diffs need access to ClusterReports."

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
        className="flex items-center gap-1.5 text-left text-xs text-theme-text-secondary hover:text-theme-text-primary"
      >
        <CollapseChevron open={open} className="h-3.5 w-3.5 shrink-0" />
        {summary}
      </button>
      <Collapse open={open} id={panelId} mountLazily>
        <div className="pt-1.5 pl-5">{children}</div>
      </Collapse>
    </div>
  )
}

const objectName = (namespace: string | undefined, name: string) => [namespace, name].filter(Boolean).join('/')

const MAX_GROUP_TARGETS_SHOWN = 8
const MAX_GROUP_OUTLINE_ENTRIES = 10

function PlanEntryHead({ entry, showSource = false }: { entry: SveltosPlanEntry; showSource?: boolean }) {
  return (
    <span className="flex min-w-0 flex-wrap items-center gap-2">
      <Badge severity={ACTION_TONE[entry.action] ?? 'neutral'} size="sm" className="min-w-[4.5rem] shrink-0 justify-center">
        {entry.action}
      </Badge>
      {showSource && entry.source && (
        <Badge tone="structural" size="sm">{PLAN_SOURCE_LABEL[entry.source] ?? entry.source}</Badge>
      )}
      <span className="min-w-0 truncate text-theme-text-primary">
        <span className="text-theme-text-secondary">
          {entry.category === 'helmRelease' ? 'Helm release' : entry.ref.kind}
        </span>{' '}
        <span className="font-mono">
          {entry.category === 'helmRelease'
            ? objectName(entry.ref.releaseNamespace ?? entry.ref.namespace, entry.ref.releaseName || entry.ref.chartName || entry.ref.name)
            : objectName(entry.ref.namespace, entry.ref.name)}
        </span>
        {entry.category === 'helmRelease' && entry.ref.chartName && entry.ref.releaseName && entry.ref.chartName !== entry.ref.releaseName
          ? <span className="text-theme-text-tertiary"> ({entry.ref.chartName})</span>
          : null}
        {entry.version ? <span className="text-theme-text-tertiary"> · {entry.version}</span> : null}
      </span>
    </span>
  )
}

export function SveltosPlanEntryRow({
  entry,
  showSource = false,
  className,
}: {
  entry: SveltosPlanEntry
  showSource?: boolean
  className?: string
}) {
  const head = <PlanEntryHead entry={entry} showSource={showSource} />
  if (entry.withheldReason) {
    return (
      <li className={className}>
        <div className="space-y-0.5 pl-5">
          {head}
          <p className="italic text-theme-text-secondary">
            {planWithheldCopy(entry.withheldReason, entry.withheldContent)}
          </p>
        </div>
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
  return (
    <li className={className}>
      {detail ? <Disclosure summary={head}>{detail}</Disclosure> : <div className="pl-5">{head}</div>}
    </li>
  )
}

/**
 * Optional host renderers for an applied object's or Helm release's name, so a
 * host that can reach the managed cluster (Radar Hub) can link it to the live
 * object there and show its health, or OSS Radar can link local management-
 * cluster objects to its drawer. Without them the name is plain text.
 */
export interface SveltosAppliedRenderers {
  renderAppliedResource?: (resource: SveltosAppliedResource, target: SveltosRef) => ReactNode
  renderAppliedChart?: (chart: SveltosAppliedChart, target: SveltosRef) => ReactNode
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
  target: SveltosRef
} & SveltosAppliedRenderers) {
  return (
    <ul className="divide-y divide-theme-border-subtle text-xs text-theme-text-secondary">
      {charts.map(chart => (
        <li
          key={`chart/${chart.storageNamespace ?? ''}/${chart.releaseName}`}
          className="flex items-center justify-between gap-x-3 py-1.5 first:pt-0 last:pb-0"
        >
          <div className="flex min-w-0 flex-1 items-center gap-1.5">
            <Badge severity="info" size="sm" className="min-w-[5.75rem] shrink-0 justify-center">Helm release</Badge>{' '}
            <span className={clsx('font-mono text-theme-text-primary', chart.repoURL ? 'shrink-0' : 'min-w-0 truncate')}>
              {renderAppliedChart?.(chart, target) ?? objectName(chart.storageNamespace, chart.releaseName)}
            </span>
            {chart.chartVersion && <span className="shrink-0 whitespace-nowrap text-theme-text-tertiary">· {chart.chartVersion}</span>}
            {chart.repoURL && (
              <span className="min-w-0 flex-1 truncate text-theme-text-tertiary" title={chart.repoURL}>
                · {chart.repoURL}
              </span>
            )}
          </div>
          {chart.lastAppliedTime && (
            <span className="shrink-0 whitespace-nowrap text-[11px] text-theme-text-tertiary">
              applied <TimeValue timestamp={chart.lastAppliedTime} />
            </span>
          )}
        </li>
      ))}
      {resources.map(resource => (
        <li
          key={`${resource.ref.group ?? ''}/${resource.ref.kind}/${resource.ref.namespace ?? ''}/${resource.ref.name}`}
          className="flex items-center justify-between gap-x-3 py-1.5 first:pt-0 last:pb-0"
        >
          <div className="flex min-w-0 flex-1 items-center gap-1.5">
            <Badge kind={resource.ref.kind} size="sm" className="min-w-[5.75rem] shrink-0 justify-center">{resource.ref.kind}</Badge>{' '}
            <span className="min-w-0 truncate font-mono text-theme-text-primary">
              {renderAppliedResource?.(resource, target) ?? objectName(resource.ref.namespace, resource.ref.name)}
            </span>
            {resource.deploymentType === 'Local' && (
              <Badge tone="note" size="sm" className="shrink-0">on the management cluster</Badge>
            )}
          </div>
          {resource.lastAppliedTime && (
            <span className="shrink-0 whitespace-nowrap text-[11px] text-theme-text-tertiary">
              applied <TimeValue timestamp={resource.lastAppliedTime} />
            </span>
          )}
        </li>
      ))}
    </ul>
  )
}

const EMPTY_APPLIED_PROFILES_PREVIEW_LIMIT = 5

export interface SveltosEmptyAppliedProfileRef {
  kind: 'ClusterProfile' | 'Profile'
  namespace?: string
  name: string
}

export interface SveltosEmptyAppliedProfilesLineProps<T extends SveltosEmptyAppliedProfileRef> {
  profiles: readonly T[]
  renderProfile: (profile: T) => ReactNode
  label?: string
  previewLimit?: number
}

export function SveltosEmptyAppliedProfilesLine<T extends SveltosEmptyAppliedProfileRef>({
  profiles,
  renderProfile,
  label = 'Nothing recorded for:',
  previewLimit = EMPTY_APPLIED_PROFILES_PREVIEW_LIMIT,
}: SveltosEmptyAppliedProfilesLineProps<T>) {
  const [expanded, setExpanded] = useState(false)
  const { panelId, buttonProps } = useDisclosure(expanded)
  if (profiles.length === 0) return null

  const previewProfiles = profiles.slice(0, previewLimit)
  const overflowProfiles = profiles.slice(previewLimit)

  return (
    <div className="space-y-1 text-xs text-theme-text-tertiary">
      <p>
        {label}{' '}
        {previewProfiles.map((profile, index) => (
          <Fragment key={`${profile.kind}/${profile.namespace ?? ''}/${profile.name}`}>
            {index > 0 && ', '}
            {renderProfile(profile)}
          </Fragment>
        ))}
        {overflowProfiles.length > 0 && (
          <>
            {' '}
            <button
              type="button"
              {...buttonProps}
              onClick={() => setExpanded(v => !v)}
              className="font-medium text-accent-text hover:underline"
            >
              {expanded ? 'Show fewer' : `+${overflowProfiles.length} more`}
            </button>
          </>
        )}
      </p>
      {overflowProfiles.length > 0 && (
        <Collapse open={expanded} id={panelId} mountLazily>
          <p>
            {overflowProfiles.map((profile, index) => (
              <Fragment key={`${profile.kind}/${profile.namespace ?? ''}/${profile.name}`}>
                {index > 0 && ', '}
                {renderProfile(profile)}
              </Fragment>
            ))}
          </p>
        </Collapse>
      )}
    </div>
  )
}

function appliedSummary(resourcesCount: number, chartsCount: number): string {
  return [
    chartsCount > 0 && pluralize(chartsCount, 'Helm release'),
    resourcesCount > 0 && pluralize(resourcesCount, 'object'),
  ].filter(Boolean).join(' · ') || 'nothing'
}

function formatPlanGroupHeadline(summary: string | undefined, targetCount: number): string {
  const clusterPhrase = pluralize(targetCount, 'cluster')
  if (!summary) return `Dry-run plan for ${clusterPhrase}`
  if (/^no changes reported$/i.test(summary)) {
    return `No changes reported on ${clusterPhrase}`
  }
  if (/^plan pending\b/i.test(summary)) {
    return `${summary} on ${clusterPhrase}`
  }
  return `${summary} reported on ${clusterPhrase}`
}

export interface SveltosTargetEvidenceProps extends SveltosAppliedRenderers {
  target: SveltosRef
  dryRun: boolean
  rolloutPosition?: SveltosRolloutPosition
  applied?: SveltosAppliedEvidence
  plan?: SveltosPlan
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
  const resources = applied?.resources?.items ?? []
  const charts = applied?.charts?.items ?? []
  const resourcesCount = applied?.resources?.total ?? resources.length
  const chartsCount = applied?.charts?.total ?? charts.length
  const hasAppliedRows = resources.length > 0 || charts.length > 0
  const hasAppliedSummary = hasAppliedRows || resourcesCount > 0 || chartsCount > 0 || Boolean((sveltosPageTruncated(applied?.resources) || sveltosPageTruncated(applied?.charts)))
  const entries = plan?.entries?.items ?? []
  const pending = plan?.pending ?? []
  const failed = plan?.failed ?? []
  const showPrevious = plan?.freshness?.status === 'previousSpec'
  const hasUnknownActions = (plan?.actionCounts?.other ?? 0) > 0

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
            <div className="space-y-1.5">
              <p className="font-medium text-theme-text-primary">
                {plan.summary ? `Dry-run plan: ${plan.summary}` : 'Dry-run plan'}
                {pending.length > 0 && (
                  <span className="font-normal text-theme-text-secondary">
                    {' · '}Sveltos hasn't reported {pending.join(' and ')} for this cluster yet
                  </span>
                )}
              </p>
              {plan.detail === 'structure' && (
                <p className="text-theme-text-secondary">
                  Structure only: {PLAN_STRUCTURE_REASON_COPY}
                </p>
              )}
              {showPrevious && (
                <p className="text-theme-text-secondary">
                  ClusterSummary still has the previous profile spec; this report may reflect it.
                </p>
              )}
              {hasUnknownActions && (
                <p className="text-theme-text-secondary">
                  Plan may be partial: Sveltos reported an unrecognized action.
                </p>
              )}
              {failed.length > 0 && (
                <p className="text-theme-text-secondary">
                  Plan may be partial: {failed.join(', ')} failed while computing the dry run.
                </p>
              )}
              {entries.length > 0 && (
                <ul className="space-y-2">
                  {entries.map((entry, index) => <SveltosPlanEntryRow key={index} entry={entry} />)}
                </ul>
              )}
              {(plan.entriesExcludedNoAction ?? 0) > 0 && (
                <p className="text-theme-text-tertiary">
                  {pluralize(plan.entriesExcludedNoAction!, 'unchanged entry', 'unchanged entries')} omitted.
                </p>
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
          : applied?.appliedState === 'ownerMismatch' ? (
            <p className="text-theme-text-secondary">
              The applied record belongs to a different profile with this name.
            </p>
          ) : loading && !applied ? <p className="text-theme-text-secondary">Reading applied objects…</p>
          : applied && hasAppliedRows ? (
            <Disclosure summary={<>Applied (recorded by Sveltos): {appliedSummary(resourcesCount, chartsCount)}</>}>
              <div className="space-y-1">
                {applied.historical && (
                  <p className="text-theme-text-secondary">
                    Recorded before the current cluster registration; awaiting reconciliation.
                  </p>
                )}
                <SveltosAppliedList
                  resources={resources}
                  charts={charts}
                  target={target}
                  renderAppliedResource={applied.historical ? undefined : renderAppliedResource}
                  renderAppliedChart={applied.historical ? undefined : renderAppliedChart}
                />
                {(sveltosPageTruncated(applied.resources) || sveltosPageTruncated(applied.charts)) && (
                  <p className="text-theme-text-tertiary">Applied object list was shortened to fit the response size limit.</p>
                )}
              </div>
            </Disclosure>
          ) : applied && hasAppliedSummary ? (
            <div className="space-y-0.5 text-theme-text-secondary">
              <p>Applied (recorded by Sveltos): {appliedSummary(resourcesCount, chartsCount)}</p>
              {applied.historical && (
                <p>Recorded before the current cluster registration; awaiting reconciliation.</p>
              )}
              {(sveltosPageTruncated(applied.resources) || sveltosPageTruncated(applied.charts)) && (
                <p className="text-theme-text-tertiary">Applied object list was shortened to fit the response size limit.</p>
              )}
            </div>
          ) : applied && (applied.appliedState === 'noConfiguration' || applied.appliedState === 'noProfileGroup' || applied.appliedState === 'recorded') ? (
            <p className="text-theme-text-secondary">Applied (recorded by Sveltos): nothing</p>
          ) : null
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
  /** Optional click handler to focus/pin a representative target cluster to inspect its per-target report. */
  onSelectTarget?: (target: SveltosRef) => void
}

/** Renders server-grouped dry-run plan outlines with selectable member clusters; full diffs open per target. */
export function SveltosPlanOverview({
  groups = [],
  omittedGroups = 0,
  unavailableCount = 0,
  loading,
  error,
  unsupportedNote,
  truncated,
  onSelectTarget,
}: SveltosPlanOverviewProps) {
  if (unsupportedNote) {
    return (
      <div className="rounded-xl border border-theme-border bg-theme-surface px-4 py-3 text-xs text-theme-text-secondary shadow-theme-sm">
        Dry-run plan overview unavailable: {unsupportedNote}
      </div>
    )
  }
  if (error) {
    return (
      <div className="rounded-xl border border-theme-border bg-theme-surface px-4 py-3 text-xs text-theme-text-secondary shadow-theme-sm">
        Dry-run plan overview unavailable: {error}
      </div>
    )
  }
  if (loading && groups.length === 0 && unavailableCount === 0 && omittedGroups === 0) {
    return (
      <div className="rounded-xl border border-theme-border bg-theme-surface px-4 py-3 text-xs text-theme-text-secondary shadow-theme-sm">
        Reading dry-run plans…
      </div>
    )
  }
  if (groups.length === 0 && unavailableCount === 0 && omittedGroups === 0) return null

  const groupTargetCount = (group: SveltosPlanGroup) => group.targets.total
  const plannedCount = groups.reduce((sum, group) => sum + groupTargetCount(group), 0)

  return (
    <div className="space-y-3 rounded-xl border border-theme-border bg-theme-surface p-4 text-xs shadow-theme-sm">
      {groups.length > 0 && (
        <div className="space-y-2.5">
          {groups.length > 1 && (
            <div className="flex flex-wrap items-center justify-between gap-2">
              <h2 className="text-sm font-semibold text-theme-text-primary">
                Dry-run plans across {pluralize(plannedCount, 'cluster')}
              </h2>
              <Badge severity="neutral" size="sm">{pluralize(groups.length, 'plan group')}</Badge>
            </div>
          )}
          <div className="space-y-2">
            {groups.map((group, index) => {
              const targetCount = groupTargetCount(group)
              const headline = formatPlanGroupHeadline(group.summary, targetCount)
              const pending = group.pending ?? []
              const failed = group.failed ?? []
              const hasWithheld = Boolean((group.withheldReasons?.length ?? 0) > 0)
              const showPrevious = group.freshness?.status === 'previousSpec'
              const isActionOutline = group.groupingBasis === 'action_outline'
              const entries = group.entries?.items ?? []
              const visibleEntries = entries.slice(0, MAX_GROUP_OUTLINE_ENTRIES)
              const outlineTotal = Math.max(group.entries?.total ?? entries.length, entries.length)
              const hiddenEntries = Math.max(0, outlineTotal - visibleEntries.length)
              const visibleTargets = group.targets.items.slice(0, MAX_GROUP_TARGETS_SHOWN)
              const hiddenTargets = Math.max(0, targetCount - visibleTargets.length)
              const groupKey = group.targets.items[0] ? `${sveltosClusterKey(group.targets.items[0])}:${index}` : String(index)

              return (
                <div
                  key={groupKey}
                  className={groups.length > 1 ? 'card-inner space-y-2 p-3' : 'space-y-2'}
                >
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="text-sm font-semibold text-theme-text-primary">{headline}</span>
                    {isActionOutline && (
                      <Badge tone="structural" size="sm">Grouped by action outline</Badge>
                    )}
                    {group.detail === 'structure' && (
                      <Badge tone="note" size="sm">Structure only</Badge>
                    )}
                    {group.detail !== 'structure' && hasWithheld && (
                      <Badge tone="note" size="sm">Some diffs withheld</Badge>
                    )}
                  </div>

                  {isActionOutline && (
                    <p className="text-theme-text-tertiary">
                      Grouped by visible action and resource outline. Select a cluster to inspect its full diff.
                    </p>
                  )}

                  {visibleTargets.length > 0 && (
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span className="text-theme-text-tertiary">
                        {pluralize(targetCount, 'cluster')}:
                      </span>
                      {visibleTargets.map(ref => {
                        const label = objectName(ref.namespace, ref.name)
                        return onSelectTarget ? (
                          <button
                            key={sveltosClusterKey(ref)}
                            type="button"
                            onClick={() => onSelectTarget(ref)}
                            className="rounded border border-theme-border bg-theme-elevated px-1.5 py-0.5 font-mono text-[11px] font-medium text-accent-text hover:bg-theme-hover hover:underline"
                          >
                            {label}
                          </button>
                        ) : (
                          <span
                            key={sveltosClusterKey(ref)}
                            className="rounded border border-theme-border bg-theme-elevated px-1.5 py-0.5 font-mono text-[11px] text-theme-text-primary"
                          >
                            {label}
                          </span>
                        )
                      })}
                      {hiddenTargets > 0 && (
                        <span className="text-theme-text-tertiary">
                          +{hiddenTargets} more ({targetCount} total)
                        </span>
                      )}
                    </div>
                  )}

                  {visibleEntries.length > 0 && (
                    <ul className="space-y-1.5 border-t border-theme-border-subtle pt-2">
                      {visibleEntries.map((entry, entryIndex) => (
                        <li key={entryIndex}>
                          <PlanEntryHead entry={entry} />
                        </li>
                      ))}
                    </ul>
                  )}
                  {hiddenEntries > 0 && (
                    <p className="text-theme-text-tertiary">
                      +{pluralize(hiddenEntries, 'more entry', 'more entries')} — select a cluster to inspect its full report.
                    </p>
                  )}
                  {(group.entriesExcludedNoAction ?? 0) > 0 && (
                    <p className="text-theme-text-tertiary">
                      {pluralize(group.entriesExcludedNoAction!, 'unchanged entry', 'unchanged entries')} omitted.
                    </p>
                  )}

                  {pending.length > 0 && (
                    <p className="text-theme-text-secondary">
                      Sveltos hasn't reported {pending.join(' and ')} for {targetCount === 1 ? 'this cluster' : 'these clusters'} yet.
                    </p>
                  )}
                  {showPrevious && (
                    <p className="text-theme-text-secondary">
                      ClusterSummary still has the previous profile spec; this report may reflect it.
                    </p>
                  )}
                  {(group.actionCounts?.other ?? 0) > 0 && (
                    <p className="text-theme-text-secondary">
                      Plan may be partial: Sveltos reported an unrecognized action.
                    </p>
                  )}
                  {failed.length > 0 && (
                    <p className="text-warning-text">
                      Plan may be partial: {failed.join(', ')} failed while computing the dry run.
                    </p>
                  )}
                  {group.detail === 'structure' && (
                    <p className="text-theme-text-secondary">
                      {PLAN_STRUCTURE_REASON_COPY}
                    </p>
                  )}
                  {group.truncated && (
                    <p className="text-theme-text-tertiary">Plan entries were shortened to fit the response size limit.</p>
                  )}
                </div>
              )
            })}
          </div>
        </div>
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
