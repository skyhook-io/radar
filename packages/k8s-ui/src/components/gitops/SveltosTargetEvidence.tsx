import { Fragment, useState, type ReactNode } from 'react'
import { clsx } from 'clsx'
import { Badge, type BadgeSeverity } from '../ui/Badge'
import { Collapse, useDisclosure } from '../ui/Collapse'
import { Disclosure } from '../ui/Disclosure'
import { TimeValue } from '../ui/ScheduleValue'
import { DiffLine } from '../shared/UnifiedDiff'
import { pluralize } from '../../utils/pluralize'
import {
  formatSveltosAppliedSummary,
  sveltosClusterKey,
  sveltosPageTruncated,
} from './sveltos-display'
import type {
  SveltosAppliedChart,
  SveltosAppliedEvidence,
  SveltosAppliedResource,
  SveltosRef,
  SveltosPlanEntry,
  SveltosPlan,
  SveltosPlanGroup,
  SveltosPlanWithheldContent,
  SveltosPlanWithheldReason,
} from '../../types/sveltos'
import { SveltosRefreshNotice, SveltosRetryButton } from './SveltosRefreshNotice'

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

export function sveltosPlanCaveats(plan: SveltosPlan | undefined) {
  const excluded = plan?.entriesExcludedNoAction ?? 0
  return {
    structureOnly: plan?.detail === 'structure'
      ? "Radar couldn't verify whether this profile reads from a Secret, so diffs need access to ClusterReports."
      : undefined,
    removalPending: plan?.removalPreviewPending ? 'Awaiting a removal preview from Sveltos.' : undefined,
    unknownAction: (plan?.actionCounts?.other ?? 0) > 0
      ? 'Plan may be partial: Sveltos reported an unrecognized action.'
      : undefined,
    failed: plan?.failed?.length
      ? `Plan may be partial: ${plan.failed.join(', ')} failed while computing the dry run.`
      : undefined,
    unchangedOmitted: excluded > 0 ? `${pluralize(excluded, 'unchanged entry', 'unchanged entries')} omitted` : undefined,
    shortened: plan?.truncated ? 'Plan entries were shortened to fit the response size limit.' : undefined,
  }
}

const ACTION_TONE: Record<string, BadgeSeverity> = {
  Create: 'success',
  Install: 'success',
  Update: 'warning',
  'Update Values': 'warning',
  Upgrade: 'warning',
  Delete: 'alert',
  Conflict: 'error',
  Error: 'error',
}

const evidenceDisclosureHeader = 'max-w-fit text-xs text-theme-text-secondary hover:text-theme-text-primary'

const objectName = (namespace: string | undefined, name: string) => [namespace, name].filter(Boolean).join('/')

const MAX_GROUP_TARGETS_SHOWN = 8
const MAX_GROUP_OUTLINE_ENTRIES = 10

function PlanEntryHead({ entry, showSource = false }: { entry: SveltosPlanEntry; showSource?: boolean }) {
  return (
    <span className="flex min-w-0 items-start gap-2">
      <Badge severity={ACTION_TONE[entry.action] ?? 'neutral'} size="sm" className="min-w-[4.5rem] shrink-0 justify-center">
        {entry.action}
      </Badge>
      {showSource && entry.source && (
        <Badge tone="structural" size="sm" className="shrink-0">{PLAN_SOURCE_LABEL[entry.source] ?? entry.source}</Badge>
      )}
      <span className="min-w-0 [overflow-wrap:anywhere] text-theme-text-primary">
        <span className="text-theme-text-secondary">
          {entry.category === 'helm_release' ? 'Helm release' : entry.ref.kind}
        </span>{' '}
        <span className="font-mono">
          {entry.category === 'helm_release'
            ? objectName(entry.ref.releaseNamespace, entry.ref.releaseName || '—')
            : objectName(entry.ref.namespace, entry.ref.name ?? '')}
        </span>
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
      {detail ? (
        <Disclosure summary={head} summaryClassName={evidenceDisclosureHeader} chevronClassName="h-3.5 w-3.5 shrink-0" inheritColor={false} mountLazily defaultOpen={entry.action === 'Conflict'}>
          <div className="pt-1.5 pl-5">{detail}</div>
        </Disclosure>
      ) : <div className="pl-5">{head}</div>}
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
  renderAppliedResource?: (resource: SveltosAppliedResource) => ReactNode
  renderAppliedChart?: (chart: SveltosAppliedChart) => ReactNode
}

export function SveltosAppliedList({
  resources = [],
  charts = [],
  renderAppliedResource,
  renderAppliedChart,
}: {
  resources?: readonly SveltosAppliedResource[]
  charts?: readonly SveltosAppliedChart[]
} & SveltosAppliedRenderers) {
  return (
    <ul className="divide-y divide-theme-border-subtle text-xs text-theme-text-secondary">
      {charts.map(chart => (
        <li
          key={`chart/${chart.releaseNamespace ?? ''}/${chart.releaseName}`}
          className="flex items-center justify-between gap-x-3 py-1.5 first:pt-0 last:pb-0"
        >
          <div className="flex min-w-0 flex-1 items-center gap-1.5">
            <Badge severity="info" size="sm" className="min-w-[5.75rem] shrink-0 justify-center">Helm release</Badge>{' '}
            <span className={clsx('font-mono text-theme-text-primary', chart.repositoryURL ? 'shrink-0' : 'min-w-0 truncate')}>
              {renderAppliedChart?.(chart) ?? objectName(chart.releaseNamespace, chart.releaseName)}
            </span>
            {chart.chartVersion && <span className="shrink-0 whitespace-nowrap text-theme-text-tertiary">· {chart.chartVersion}</span>}
            {chart.repositoryURL && (
              <span className="min-w-0 flex-1 truncate text-theme-text-tertiary" title={chart.repositoryURL}>
                · {chart.repositoryURL}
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
              {renderAppliedResource?.(resource) ?? objectName(resource.ref.namespace, resource.ref.name)}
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
  label: string
}

export function SveltosEmptyAppliedProfilesLine<T extends SveltosEmptyAppliedProfileRef>({
  profiles,
  renderProfile,
  label,
}: SveltosEmptyAppliedProfilesLineProps<T>) {
  const [expanded, setExpanded] = useState(false)
  const { panelId, buttonProps } = useDisclosure(expanded)
  if (profiles.length === 0) return null

  const previewLimit = profiles.length <= EMPTY_APPLIED_PROFILES_PREVIEW_LIMIT + 1
    ? profiles.length : EMPTY_APPLIED_PROFILES_PREVIEW_LIMIT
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

function formatPlanGroupHeadline(group: SveltosPlanGroup, targetCount: number): string {
  const clusterPhrase = pluralize(targetCount, 'cluster')
  if (!group.summary) return `Dry-run plan for ${clusterPhrase}`
  if (group.previewState === 'clean' || group.pending?.length) {
    return `${group.summary} on ${clusterPhrase}`
  }
  return `${group.summary} reported on ${clusterPhrase}`
}

export interface SveltosTargetEvidenceProps extends SveltosAppliedRenderers {
  dryRun: boolean
  applied?: SveltosAppliedEvidence
  plan?: SveltosPlan
  loading?: boolean
  error?: string
  onRetry?: () => void
}

export function SveltosTargetEvidence({
  dryRun,
  applied,
  plan,
  loading,
  error,
  onRetry,
  renderAppliedResource,
  renderAppliedChart,
}: SveltosTargetEvidenceProps) {
  const resources = applied?.resources?.items ?? []
  const charts = applied?.charts?.items ?? []
  const resourcesCount = applied?.resources?.total ?? resources.length
  const chartsCount = applied?.charts?.total ?? charts.length
  const hasAppliedRows = resources.length > 0 || charts.length > 0
  const hasAppliedSummary = hasAppliedRows || resourcesCount > 0 || chartsCount > 0 || Boolean((sveltosPageTruncated(applied?.resources) || sveltosPageTruncated(applied?.charts)))
  const entries = plan?.entries?.items ?? []
  const pending = plan?.pending ?? []
  const caveats = sveltosPlanCaveats(plan)

  return (
    <div className="space-y-2 text-xs">
      {error && (dryRun ? plan : applied) && <SveltosRefreshNotice message={error} onRetry={onRetry} />}
      {dryRun && (
        !plan && error ? <p className="text-theme-text-secondary">Dry-run plan unavailable: {error}{' '}<SveltosRetryButton onRetry={onRetry} /></p>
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
              {caveats.structureOnly && <p className="text-theme-text-secondary">Structure only: {caveats.structureOnly}</p>}
              {caveats.removalPending && <p className="text-theme-text-secondary">{caveats.removalPending}</p>}
              {caveats.unknownAction && <p className="text-theme-text-secondary">{caveats.unknownAction}</p>}
              {caveats.failed && <p className="text-theme-text-secondary">{caveats.failed}</p>}
              {entries.length > 0 && (
                <ul className="space-y-2">
                  {entries.map((entry, index) => <SveltosPlanEntryRow key={index} entry={entry} />)}
                </ul>
              )}
              {caveats.unchangedOmitted && <p className="text-theme-text-tertiary">{caveats.unchangedOmitted}.</p>}
              {caveats.shortened && <p className="text-theme-text-tertiary">{caveats.shortened}</p>}
            </div>
          )
      )}
      {!dryRun && (
        !applied && error ? <p className="text-theme-text-secondary">Applied objects unavailable: {error}{' '}<SveltosRetryButton onRetry={onRetry} /></p>
          : applied?.unavailable ? <p className="text-theme-text-secondary">Applied objects unavailable: {applied.unavailable}</p>
          : applied?.appliedState === 'owner_mismatch' ? (
            <p className="text-theme-text-secondary">
              The applied record belongs to a different profile with this name.
            </p>
          ) : loading && !applied ? <p className="text-theme-text-secondary">Reading applied objects…</p>
          : applied && hasAppliedRows ? (
            <Disclosure
              summary={<>Applied (recorded by Sveltos): {formatSveltosAppliedSummary(resourcesCount, chartsCount) || 'nothing'}</>}
              summaryClassName={evidenceDisclosureHeader}
              chevronClassName="h-3.5 w-3.5 shrink-0"
              inheritColor={false}
              mountLazily
            >
              <div className="space-y-1 pt-1.5 pl-5">
                {applied.historical && (
                  <p className="text-theme-text-secondary">
                    Recorded before the current cluster registration; awaiting reconciliation.
                  </p>
                )}
                <SveltosAppliedList
                  resources={resources}
                  charts={charts}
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
              <p>Applied (recorded by Sveltos): {formatSveltosAppliedSummary(resourcesCount, chartsCount) || 'nothing'}</p>
              {applied.historical && (
                <p>Recorded before the current cluster registration; awaiting reconciliation.</p>
              )}
              {(sveltosPageTruncated(applied.resources) || sveltosPageTruncated(applied.charts)) && (
                <p className="text-theme-text-tertiary">Applied object list was shortened to fit the response size limit.</p>
              )}
            </div>
          ) : applied && (applied.appliedState === 'no_configuration' || applied.appliedState === 'no_profile_group' || applied.appliedState === 'recorded') ? (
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
  onRetry?: () => void
  truncated?: boolean
  /** Optional click handler to focus/pin a representative target cluster to inspect its per-target report. */
  onSelectTarget?: (target: SveltosRef) => void
  targetName?: (target: SveltosRef) => string | undefined
}

/** Renders server-grouped dry-run plan outlines with selectable member clusters; full diffs open per target. */
export function SveltosPlanOverview({
  groups: loadedGroups,
  omittedGroups = 0,
  unavailableCount = 0,
  loading,
  error,
  onRetry,
  truncated,
  onSelectTarget,
  targetName,
}: SveltosPlanOverviewProps) {
  const groups = loadedGroups ?? []
  const refreshNotice = loadedGroups && error && <SveltosRefreshNotice message={error} onRetry={onRetry} />
  if (!loadedGroups && error) {
    return (
      <div className="rounded-xl border border-theme-border bg-theme-surface px-4 py-3 text-xs text-theme-text-secondary shadow-theme-sm">
        Dry-run plan overview unavailable: {error}{' '}<SveltosRetryButton onRetry={onRetry} />
      </div>
    )
  }
  if (loading && !loadedGroups) {
    return (
      <div className="rounded-xl border border-theme-border bg-theme-surface px-4 py-3 text-xs text-theme-text-secondary shadow-theme-sm">
        Reading dry-run plans…
      </div>
    )
  }
  if (groups.length === 0 && unavailableCount === 0 && omittedGroups === 0) return refreshNotice || null

  const groupTargetCount = (group: SveltosPlanGroup) => group.targets.total
  const plannedCount = groups.reduce((sum, group) => sum + groupTargetCount(group), 0)

  return (
    <div className="space-y-3 rounded-xl border border-theme-border bg-theme-surface p-4 text-xs shadow-theme-sm">
      {refreshNotice}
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
              const headline = formatPlanGroupHeadline(group, targetCount)
              const pending = group.pending ?? []
              const caveats = sveltosPlanCaveats(group)
              const hasWithheld = Boolean((group.withheldReasons?.length ?? 0) > 0)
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
                    {group.detail === 'structure' && (
                      <Badge tone="note" size="sm">Structure only</Badge>
                    )}
                    {group.detail !== 'structure' && hasWithheld && (
                      <Badge tone="note" size="sm">Some diffs withheld</Badge>
                    )}
                  </div>

                  <p className="text-theme-text-tertiary">
                    Clusters with the same planned actions are grouped together. Select a cluster to see its plan.
                  </p>

                  {visibleTargets.length > 0 && (
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span className="text-theme-text-tertiary">
                        {pluralize(targetCount, 'cluster')}:
                      </span>
                      {visibleTargets.map(ref => {
                        const registration = objectName(ref.namespace, ref.name)
                        const label = targetName?.(ref)
                        const displayName = label && label !== registration ? `${label} · ${registration}` : registration
                        return onSelectTarget ? (
                          <button
                            key={sveltosClusterKey(ref)}
                            type="button"
                            onClick={() => onSelectTarget(ref)}
                            className="rounded border border-theme-border bg-theme-elevated px-1.5 py-0.5 font-mono text-[11px] font-medium text-accent-text hover:bg-theme-hover hover:underline"
                          >
                            {displayName}
                          </button>
                        ) : (
                          <span
                            key={sveltosClusterKey(ref)}
                            className="rounded border border-theme-border bg-theme-elevated px-1.5 py-0.5 font-mono text-[11px] text-theme-text-primary"
                          >
                            {displayName}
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
                  {caveats.unchangedOmitted && <p className="text-theme-text-tertiary">{caveats.unchangedOmitted}.</p>}

                  {pending.length > 0 && (
                    <p className="text-theme-text-secondary">
                      Sveltos hasn't reported {pending.join(' and ')} for {targetCount === 1 ? 'this cluster' : 'these clusters'} yet.
                    </p>
                  )}
                  {caveats.removalPending && <p className="text-theme-text-secondary">{caveats.removalPending}</p>}
                  {caveats.unknownAction && <p className="text-theme-text-secondary">{caveats.unknownAction}</p>}
                  {caveats.failed && <p className="text-warning-text">{caveats.failed}</p>}
                  {caveats.structureOnly && <p className="text-theme-text-secondary">{caveats.structureOnly}</p>}
                  {caveats.shortened && <p className="text-theme-text-tertiary">{caveats.shortened}</p>}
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
