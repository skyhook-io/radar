import { Fragment, useMemo, useState } from 'react'
import { AlertTriangle, ExternalLink, FileCode2, FileText, HelpCircle, Server, SlidersHorizontal } from 'lucide-react'
import { clsx } from 'clsx'
import yaml from 'yaml'
import { Badge } from '../ui/Badge'
import { CodeViewer } from '../ui/CodeViewer'
import { Collapse, CollapseChevron, useDisclosure } from '../ui/Collapse'
import { AlertBanner } from '../ui/drawer-components'
import { PaneLoader } from '../ui/PaneLoader'
import { TimeValue } from '../ui/ScheduleValue'
import { StatusDot } from '../ui/status-tone'
import { ManagedByChip } from '../shared/ManagedByChip'
import { SveltosTargetLink } from '../resources/renderers/SveltosRenderers'
import type { ResourceRef } from '../../types/core'
import { SEVERITY_TEXT } from '../../utils/badge-colors'
import { uniqueGitOpsPermissions } from '../../utils/gitops-permissions'
import { kindToPluralWithGroup } from '../../utils/navigation'
import { pluralize } from '../../utils/pluralize'
import { gapReasonText } from '../../utils/read-actions'
import { boundedCountLabel } from '../../utils/resource-coverage'
import { GitOpsDetailFact, GitOpsDetailHeader, GitOpsDetailTabBar, type GitOpsDetailTabItem } from './GitOpsDetailHeader'
import { SveltosProfileConfigView } from './SveltosProfileConfigView'
import { SveltosPlanOverview, SveltosTargetEvidence, isSveltosPlanSameAcrossClusters } from './SveltosTargetEvidence'
import { SveltosTargetBadge, SveltosTargetList } from './SveltosTargetList'
import { SveltosTargetingEvidence } from './SveltosTargetingEvidence'
import {
  SVELTOS_CONFIG_GROUP,
  SVELTOS_STATE_LABEL,
  SVELTOS_STATE_TONE,
  formatSveltosCompactTargets,
  formatSveltosDeploysSummary,
  isSveltosClusterTarget,
  sveltosClusterKey,
  sveltosPauseLabel,
  sveltosRolloutWaitingSentence,
  sveltosSyncModeLabel,
  sveltosTargetApiKey,
  sveltosTargetParam,
  type SveltosCleanupRecord,
  type SveltosClusterRef,
  type SveltosProfileDetail,
  type SveltosSelectedTarget,
  type SveltosTargetDetail,
  type SveltosTargetState,
} from './sveltos-display'
import {
  SveltosHostLinkElement,
  activateHostLink,
  createHostAppliedChartRenderer,
  createHostAppliedResourceRenderer,
  useNoopExplainTarget,
  useNoopPlanOverview,
  useNoopProfileCandidates,
  useNoopTargetEvidence,
  type SveltosHostAdapter,
} from './sveltos-host-adapter'

export type SveltosProfileDetailTab = 'Clusters' | 'Plan' | 'Config' | 'YAML'

const REDUCED_LIMIT = 10

const PROFILE_FACTS_TRUNCATED_SECTIONS = new Set([
  'specSummary.clusterSelector.matchLabels',
  'specSummary.clusterSelector.matchExpressions',
  'specSummary.clusterRefs',
  'specSummary.setRefs',
  'dependsOn',
])

const ATTENTION_STATES: readonly SveltosTargetState[] = [
  'failed',
  'conflict',
  'wouldConflict',
  'blocked',
  'waiting',
]

export interface SveltosProfileDetailViewProps {
  kind: string
  namespace: string
  name: string
  namespaces?: readonly string[]
  detail?: SveltosProfileDetail
  targets: SveltosTargetDetail[]
  targetsTotal?: number
  cleanup?: SveltosCleanupRecord[]
  cleanupTotal?: number
  cleanupTruncated?: boolean
  cleanupHasMore?: boolean
  cleanupPageReset?: boolean
  cleanupPageResetPaused?: boolean
  onLoadMoreCleanup?: () => void
  loadingMoreCleanup?: boolean
  removalPreviews?: SveltosTargetDetail[]
  removalPreviewsTotal?: number
  removalPreviewsTruncated?: boolean
  removalPreviewsHasMore?: boolean
  removalPreviewsPageReset?: boolean
  removalPreviewsPageResetPaused?: boolean
  onLoadMoreRemovalPreviews?: () => void
  loadingMoreRemovalPreviews?: boolean
  selectedTarget?: string
  selectedTargetEnvelope?: SveltosSelectedTarget
  onSelectTarget?: (ref: SveltosClusterRef) => void
  loading?: boolean
  isPlaceholderData?: boolean
  error?: string
  unsupportedNote?: string
  tooLarge?: boolean
  tooLargeMessage?: string
  limit: number
  onReduceLimit?: (nextLimit: number) => void
  hasMore?: boolean
  onLoadMore?: () => void
  loadingMore?: boolean
  pageReset?: boolean
  pageResetPaused?: boolean
  onReloadPages?: () => void
  loadMoreError?: string
  query: string
  onQueryChange: (q: string) => void
  stateFilter?: SveltosTargetState
  onStateFilterChange: (state: SveltosTargetState | undefined) => void
  adapter: SveltosHostAdapter
}

function SveltosProfileTargetEvidenceRow({
  profile,
  dryRun,
  target,
  isOpen,
  adapter,
}: {
  profile: { kind: string; namespace: string; name: string }
  dryRun: boolean
  target: SveltosTargetDetail
  isOpen: boolean
  adapter: SveltosHostAdapter
}) {
  const alreadyLoaded = target.applied !== undefined || target.plan !== undefined
  const useTargetEvidence = adapter.useTargetEvidence ?? useNoopTargetEvidence
  const evidence = useTargetEvidence(profile, target.ref, {
    enabled: !alreadyLoaded && isOpen,
    isOpen,
    dryRun,
    targetDetail: target,
  })
  const resolved = evidence.target ?? target
  const targetMeta = adapter.resolveTargetMeta?.(target.ref, resolved)
  const renderAppliedResource = createHostAppliedResourceRenderer(adapter, target.ref)
  const renderAppliedChart = createHostAppliedChartRenderer(adapter, target.ref)

  return (
    <div className="space-y-2.5">
      {targetMeta?.renderWorkloadHealth?.(resolved)}
      <div className={dryRun ? adapter.sensitiveClassName : undefined}>
        <SveltosTargetEvidence
          target={target.ref}
          dryRun={dryRun}
          rolloutPosition={resolved.rolloutPosition}
          applied={resolved.applied}
          plan={resolved.plan}
          loading={!alreadyLoaded && Boolean(evidence.loading)}
          error={evidence.unsupportedNote ? undefined : evidence.error}
          unsupportedNote={alreadyLoaded ? undefined : evidence.unsupportedNote}
          renderAppliedResource={renderAppliedResource}
          renderAppliedChart={renderAppliedChart}
        />
      </div>
    </div>
  )
}

function ProfileGlanceStrip({
  detail,
  stateFilter,
  onSelectStateFilter,
}: {
  detail: SveltosProfileDetail
  stateFilter: SveltosTargetState | undefined
  onSelectStateFilter: (next: SveltosTargetState | undefined) => void
}) {
  const { delivery } = detail
  const isDryRun = detail.syncMode === 'DryRun'
  const stateCounts = detail.stateCounts ?? { total: delivery.counts.total }
  const total = delivery.counts.total
  const unreadCount = delivery.counts.unread ?? 0
  const isPartial = delivery.coverageStatus === 'partial'
  const isUnknownCertainty = delivery.certainty === 'unknown'
  const isLowerBound = delivery.certainty === 'lowerBound' || (isPartial && !isUnknownCertainty)
  const boundCount = (n: number) => (isLowerBound ? `≥${n}` : String(n))

  const attentionCounts = ATTENTION_STATES.map(state => {
    const count =
      state === 'failed' ? (stateCounts.failed ?? 0)
        : state === 'conflict' ? (stateCounts.conflict ?? 0)
        : state === 'wouldConflict' ? (stateCounts.wouldConflict ?? 0)
        : state === 'blocked' ? (stateCounts.blocked ?? 0)
        : (stateCounts.waiting ?? 0)
    return { state, count }
  }).filter(item => item.count > 0)
  const attentionTotal = attentionCounts.reduce((sum, item) => sum + item.count, 0)
  const attentionToneClass =
    delivery.urgency === 'critical'
      ? SEVERITY_TEXT.error
      : delivery.urgency === 'warning'
        ? SEVERITY_TEXT.warning
        : 'text-theme-text-primary'

  const rolloutMeta = [
    detail.maxUpdate && `Max update ${detail.maxUpdate}`,
    detail.tier !== undefined && `Tier ${detail.tier}`,
    detail.dependsOn?.length ? pluralize(detail.dependsOn.length, 'dependency', 'dependencies') : undefined,
  ].filter(Boolean).join(' · ')

  const deliveryHeadline = delivery.breakdown || delivery.badgeLabel

  return (
    <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
      <div className="min-w-0 rounded-xl border border-theme-border bg-theme-surface px-4 py-3 shadow-theme-sm">
        <div className="flex h-6 items-center justify-between gap-2">
          <span className="text-[11px] font-medium uppercase tracking-wide text-theme-text-tertiary">
            Delivery
          </span>
          {delivery.badgeLabel && delivery.badgeLabel !== deliveryHeadline && (
            <Badge severity={delivery.badgeSeverity} size="sm">{delivery.badgeLabel}</Badge>
          )}
        </div>
        <div className="mt-1.5 truncate text-sm font-semibold text-theme-text-primary" title={deliveryHeadline}>
          {deliveryHeadline}
        </div>
        <div className="mt-1 truncate text-[11px] text-theme-text-tertiary">
          {detail.targetsNotEvaluated
            ? 'Targets not evaluated while paused'
            : isUnknownCertainty && total === 0
              ? 'Matching clusters unknown · partial coverage'
              : isLowerBound
                ? total === 0
                  ? 'Partial coverage'
                  : `≥${pluralize(total, 'matching cluster')} · partial coverage`
                : pluralize(total, 'matching cluster')}
        </div>
      </div>

      <div className="min-w-0 rounded-xl border border-theme-border bg-theme-surface px-4 py-3 shadow-theme-sm">
        <div className="flex h-6 items-center justify-between gap-2">
          <span className="text-[11px] font-medium uppercase tracking-wide text-theme-text-tertiary">
            Needs attention
          </span>
          {stateFilter && (
            <button
              type="button"
              onClick={() => onSelectStateFilter(undefined)}
              className="text-[11px] font-medium text-accent-text hover:underline"
            >
              Clear
            </button>
          )}
        </div>
        {detail.targetsNotEvaluated ? (
          <>
            <div className={clsx('mt-1.5 text-sm font-semibold', SEVERITY_TEXT.neutral)}>Not evaluated</div>
            <div className="mt-1 text-[11px] text-theme-text-tertiary">Resume profile to evaluate targets</div>
          </>
        ) : attentionCounts.length > 0 ? (
          <>
            <div className={clsx('mt-1.5 text-sm font-semibold', attentionToneClass)}>
              {isLowerBound ? '≥' : ''}{pluralize(attentionTotal, 'cluster')}
            </div>
            <div className="mt-1.5 flex flex-wrap gap-1.5">
              {attentionCounts.map(({ state, count }) => {
                const active = stateFilter === state
                const tone = SVELTOS_STATE_TONE[state]
                return (
                  <button
                    key={state}
                    type="button"
                    aria-pressed={active}
                    onClick={() => onSelectStateFilter(active ? undefined : state)}
                    className={clsx(
                      'inline-flex items-center gap-1 rounded-full border px-2 py-0.5 text-xs font-medium transition-colors',
                      active
                        ? 'border-accent bg-accent-muted text-theme-text-primary'
                        : 'border-theme-border bg-theme-base text-theme-text-primary hover:bg-theme-hover',
                    )}
                  >
                    <StatusDot tone={tone.dot} />
                    <span>{boundCount(count)} {SVELTOS_STATE_LABEL[state].toLowerCase()}</span>
                  </button>
                )
              })}
            </div>
            {unreadCount > 0 ? (
              <div className="mt-1 text-[11px] text-theme-text-tertiary">
                {pluralize(unreadCount, 'target')} unreadable
              </div>
            ) : isPartial ? (
              <div className="mt-1 text-[11px] text-theme-text-tertiary">
                Partial coverage
              </div>
            ) : null}
          </>
        ) : isPartial ? (
          <>
            <div className={clsx('mt-1.5 text-sm font-semibold', SEVERITY_TEXT.neutral)}>
              {delivery.certainty === 'unknown' ? 'Unknown' : 'None in readable scope'}
            </div>
            <div className="mt-1 text-[11px] text-theme-text-tertiary">
              {unreadCount > 0
                ? `${pluralize(unreadCount, 'target')} could not be read`
                : 'Some ClusterSummaries could not be read'}
            </div>
          </>
        ) : (
          <>
            <div className={clsx('mt-1.5 text-sm font-semibold', SEVERITY_TEXT.neutral)}>None</div>
            <div className="mt-1 text-[11px] text-theme-text-tertiary">
              {isDryRun ? 'Dry-run checks only' : 'No failed, blocked, or waiting clusters'}
            </div>
          </>
        )}
      </div>

      <div className="min-w-0 rounded-xl border border-theme-border bg-theme-surface px-4 py-3 shadow-theme-sm">
        <div className="flex h-6 items-center justify-between gap-2">
          <span className="text-[11px] font-medium uppercase tracking-wide text-theme-text-tertiary">
            Rollout &amp; mode
          </span>
        </div>
        <div className="mt-1.5 truncate text-sm font-semibold text-theme-text-primary">
          {sveltosSyncModeLabel(detail.syncMode) ?? 'Unknown'}
        </div>
        <div className="mt-1 truncate text-[11px] text-theme-text-tertiary" title={rolloutMeta || detail.modeNote?.text}>
          {rolloutMeta || detail.modeNote?.text || 'Default rollout settings'}
        </div>
      </div>
    </div>
  )
}

export function SveltosProfileDetailView({
  kind,
  namespace,
  name,
  namespaces = [],
  detail,
  targets,
  targetsTotal: targetsTotalProp,
  cleanup,
  cleanupTotal: cleanupTotalProp,
  cleanupTruncated: cleanupTruncatedProp,
  cleanupHasMore,
  cleanupPageReset,
  cleanupPageResetPaused,
  onLoadMoreCleanup,
  loadingMoreCleanup,
  removalPreviews,
  removalPreviewsTotal: removalPreviewsTotalProp,
  removalPreviewsTruncated: removalPreviewsTruncatedProp,
  removalPreviewsHasMore,
  removalPreviewsPageReset,
  removalPreviewsPageResetPaused,
  onLoadMoreRemovalPreviews,
  loadingMoreRemovalPreviews,
  selectedTarget,
  selectedTargetEnvelope,
  onSelectTarget,
  loading = false,
  isPlaceholderData = false,
  error,
  unsupportedNote,
  tooLarge = false,
  tooLargeMessage,
  limit,
  onReduceLimit,
  hasMore = false,
  onLoadMore,
  loadingMore = false,
  pageReset = false,
  pageResetPaused = false,
  onReloadPages,
  loadMoreError,
  query,
  onQueryChange,
  stateFilter,
  onStateFilterChange,
  adapter,
}: SveltosProfileDetailViewProps) {
  const [userTab, setUserTab] = useState<SveltosProfileDetailTab | null>(null)
  const [specYamlOpen, setSpecYamlOpen] = useState(false)
  const [explainOpen, setExplainOpen] = useState(false)
  const [explainPreselect, setExplainPreselect] = useState<{ apiKey: string; label: string } | null>(null)
  const [permissionsOpen, setPermissionsOpen] = useState(false)
  const permissionsDisclosure = useDisclosure(permissionsOpen)

  const expectedKind = kind === 'clusterprofiles' ? 'ClusterProfile' : 'Profile'
  const isDryRun = detail?.syncMode === 'DryRun'
  const activeTab: SveltosProfileDetailTab = userTab
    ? (userTab === 'Plan' && !isDryRun ? 'Clusters' : userTab)
    : (isDryRun ? 'Plan' : 'Clusters')

  const rawYaml = adapter.loadRawYaml((activeTab === 'YAML' || (activeTab === 'Config' && specYamlOpen)) && Boolean(detail))

  const totalTargetCount = detail?.delivery.counts.total ?? 0
  const planOverviewEnabled = Boolean(detail && activeTab === 'Plan' && isDryRun && totalTargetCount > 0)
  const usePlanOverview = adapter.usePlanOverview ?? useNoopPlanOverview
  const planOverview = usePlanOverview(planOverviewEnabled)
  const planOverviewPending =
    planOverviewEnabled && (planOverview.support === 'unknown' || Boolean(planOverview.loading))
  const planSameAcrossClusters =
    planOverviewEnabled &&
    isSveltosPlanSameAcrossClusters({
      groups: planOverview.groups,
      omittedGroups: planOverview.omittedGroups,
      unavailableCount: planOverview.unavailableCount,
    })

  const pauseAction = adapter.pauseAction
  const pauseDisabledReason = pauseAction?.disabledReason
  const deniedPermissions = useMemo(
    () => uniqueGitOpsPermissions([...(pauseAction?.deniedPermissions ?? [])]),
    [pauseAction?.deniedPermissions],
  )
  const deniedGrants = useMemo(
    () => deniedPermissions.map(denial => {
      const resource = denial.group ? `${denial.resource}.${denial.group}` : denial.resource
      const target = denial.name ? ` "${denial.name}"` : ''
      const scope = denial.namespace ? ` in namespace ${denial.namespace}` : ''
      return `${denial.verb} ${resource}${target}${scope}`
    }),
    [deniedPermissions],
  )
  const bindingKind = expectedKind === 'ClusterProfile' ? 'ClusterRoleBinding' : 'RoleBinding'

  const openRef = adapter.onOpenResource
    ? (ref: ResourceRef) =>
        adapter.onOpenResource!({
          kind: kindToPluralWithGroup(ref.kind, ref.group ?? ''),
          namespace: ref.namespace,
          name: ref.name,
          group: ref.group,
        })
    : undefined

  const dependencyLink = (dependency: string, target?: SveltosClusterRef) =>
    adapter.resolveDetailLink?.({
      kind: expectedKind,
      group: SVELTOS_CONFIG_GROUP,
      namespace,
      name: dependency,
      target: target ? sveltosTargetParam(target) : undefined,
    })

  const openDependency = (dependency: string, target?: SveltosClusterRef) => {
    activateHostLink(dependencyLink(dependency, target))
  }

  const summariesCoverage = detail?.coverage?.clustersummaries
  const summaryCoverageNote = useMemo(() => {
    if (!detail) return undefined
    const gaps = summariesCoverage && 'gaps' in summariesCoverage ? summariesCoverage.gaps : []
    const narrowed = summariesCoverage && 'narrowedBy' in summariesCoverage ? (summariesCoverage.narrowedBy ?? []) : []
    const hasIssue = Boolean(
      detail.partial ||
      (summariesCoverage && (summariesCoverage.status !== 'complete' || gaps.length > 0 || narrowed.length > 0)),
    )
    if (!hasIssue) return undefined
    const reasons = [...new Set(gaps.map(gap => gapReasonText(gap.code)))]
    if (reasons.length > 0) {
      return `Radar couldn't read every ClusterSummary (${reasons.join('; ')}). Delivery counts may be incomplete.`
    }
    if (narrowed.includes('namespace_pin')) {
      return "Radar is pinned to a single namespace, so ClusterSummaries in other namespaces aren't read. Delivery counts may be incomplete."
    }
    if (narrowed.includes('user_access')) {
      return 'ClusterSummary reads were narrowed to namespaces your permissions allow. Delivery counts may be incomplete.'
    }
    if (narrowed.includes('namespace_collection')) {
      return 'Radar collects ClusterSummaries only in some namespaces. Delivery counts may be incomplete.'
    }
    return "Radar couldn't read every ClusterSummary. Delivery counts may be incomplete."
  }, [detail, summariesCoverage])

  const hasExtraTruncatedMetadata = Boolean(
    detail?.envelopeTruncated?.some(section => !PROFILE_FACTS_TRUNCATED_SECTIONS.has(section)),
  )
  const hasSelectorTruncated = Boolean(
    detail?.envelopeTruncated?.some(section =>
      section === 'specSummary.clusterSelector.matchLabels' ||
      section === 'specSummary.clusterSelector.matchExpressions',
    ),
  )

  const manager = detail?.relationships?.ownership?.manager
  const worstState = detail?.delivery.state
  const pauseLabel = detail ? sveltosPauseLabel(detail.pauseState, detail.reconciliationLabel) : undefined
  const unreconciledDrift = detail?.delivery.driftTargets ?? 0
  const rolloutHaltedBy = detail?.delivery.rolloutHaltedBy
  const cleanupTotal = detail ? (cleanupTotalProp ?? detail.cleanupTotal ?? detail.cleanup.length) : 0
  const title = namespace ? `${namespace}/${name}` : name

  const deliveryIncomplete = Boolean(
    detail && (
      detail.delivery.certainty === 'lowerBound' ||
      detail.delivery.certainty === 'unknown' ||
      detail.delivery.coverageStatus === 'partial'
    ),
  )
  const rollupBadgeLabel = detail?.delivery.badgeLabel
  const showingRollupBadge = Boolean(rollupBadgeLabel && !detail?.targetsNotEvaluated && !detail?.deletionTimestamp)
  const showingStateBadge = Boolean(!showingRollupBadge && worstState && !detail?.targetsNotEvaluated && !detail?.deletionTimestamp)
  const headerBadges = detail ? (
    <>
      {showingRollupBadge && rollupBadgeLabel && (
        <Badge severity={detail.delivery.badgeSeverity} size="sm">{rollupBadgeLabel}</Badge>
      )}
      {showingStateBadge && worstState && (
        <SveltosTargetBadge state={worstState} />
      )}
      {isDryRun && !(showingRollupBadge && rollupBadgeLabel === 'Dry run') && !(showingStateBadge && worstState === 'dry-run') && (
        <Badge severity="neutral" size="sm">Dry run</Badge>
      )}
      {rolloutHaltedBy && rolloutHaltedBy.length > 0 && !(showingRollupBadge && rollupBadgeLabel === 'Rollout halted') && (
        <Badge severity="alert" size="sm">Rollout halted</Badge>
      )}
      {unreconciledDrift > 0 && !(showingRollupBadge && rollupBadgeLabel === 'Drifted') && (
        <Badge severity="warning" size="sm">
          {unreconciledDrift === 1 ? '1 drifted' : `${unreconciledDrift} drifted`}
        </Badge>
      )}
      {pauseLabel && (
        <Badge severity="neutral" size="sm">{pauseLabel}</Badge>
      )}
      {detail.deletionTimestamp && (
        <Badge severity="warning" size="sm">Terminating</Badge>
      )}
      {detail.deletionTimestamp && cleanupTotal > 0 && (
        <Badge severity="neutral" size="sm">
          {pluralize(cleanupTotal, 'cleanup record')}
        </Badge>
      )}
    </>
  ) : undefined

  const compactTargets = detail ? formatSveltosCompactTargets(detail.specSummary) : undefined
  const compactDeploys = detail ? formatSveltosDeploysSummary(detail.specSummary, detail.source) : undefined
  const hasHeaderFacts = Boolean(
    detail && (compactTargets || hasSelectorTruncated || compactDeploys || (detail.dependsOn && detail.dependsOn.length > 0)),
  )

  const headerFacts = hasHeaderFacts && detail ? (
    <div className="flex min-w-0 flex-[1_1_28rem] flex-wrap items-center gap-x-3 gap-y-1 text-[11px] text-theme-text-tertiary">
      {compactTargets ? (
        <GitOpsDetailFact label="Targets" value={compactTargets} />
      ) : hasSelectorTruncated ? (
        <GitOpsDetailFact label="Targets" value="List shortened" />
      ) : null}
      {compactDeploys && <GitOpsDetailFact label="Deploys" value={compactDeploys} />}
      {detail.dependsOn && detail.dependsOn.length > 0 && (
        <GitOpsDetailFact
          label="Depends on"
          value={
            <span className="inline-flex flex-wrap items-center gap-x-1.5">
              {detail.dependsOn.map((dep, index) => (
                <span key={dep} className="inline-flex items-center">
                  <SveltosHostLinkElement link={dependencyLink(dep)} className="text-accent-text hover:underline">
                    {dep}
                  </SveltosHostLinkElement>
                  {index < detail.dependsOn!.length - 1 && <span className="text-theme-text-tertiary">,</span>}
                </span>
              ))}
            </span>
          }
        />
      )}
    </div>
  ) : undefined

  const headerActions = detail ? (
    <>
      <div className="flex flex-wrap items-center justify-end gap-2">
        {pauseAction?.renderControl(detail)}
        {adapter.onOpenResource && (
          <button
            type="button"
            onClick={() => adapter.onOpenResource!({ kind, group: SVELTOS_CONFIG_GROUP, namespace, name })}
            className="inline-flex shrink-0 items-center gap-1.5 rounded-md border border-theme-border bg-theme-surface px-2.5 py-1.5 text-xs font-medium text-theme-text-secondary transition-colors hover:bg-theme-hover hover:text-theme-text-primary"
          >
            <ExternalLink className="h-3.5 w-3.5" aria-hidden />
            Open resource
          </button>
        )}
      </div>
      {pauseAction && pauseDisabledReason && deniedPermissions.length > 0 && (
        <div className="flex flex-col items-end text-[11px] text-theme-text-tertiary">
          <button
            type="button"
            {...permissionsDisclosure.buttonProps}
            onClick={() => setPermissionsOpen(value => !value)}
            className="inline-flex items-center gap-1 rounded px-1 hover:text-theme-text-secondary"
          >
            Read-only · <span className="underline decoration-dotted underline-offset-2">Why?</span>
            <CollapseChevron open={permissionsOpen} />
          </button>
          <Collapse open={permissionsOpen} id={permissionsDisclosure.panelId}>
            <div className="mt-1 w-[min(36rem,calc(100vw-2rem))] space-y-2 rounded border border-theme-border bg-theme-surface p-3 text-left text-xs text-theme-text-secondary">
              <p>{pauseDisabledReason}</p>
              <p>An admin can grant the Kubernetes identity access with a {bindingKind}{deniedGrants.length > 0 ? ' allowing:' : '.'}</p>
              {deniedGrants.length > 0 && (
                <ul className="list-disc space-y-1 pl-4">
                  {deniedGrants.slice(0, 4).map(grant => (
                    <li key={grant}>
                      {grant.split(' ').map((word, index) => (
                        <span key={index}><span className="inline-block max-w-full [overflow-wrap:anywhere]">{word}</span>{' '}</span>
                      ))}
                    </li>
                  ))}
                  {deniedGrants.length > 4 && <li>And {deniedGrants.length - 4} more denied permission{deniedGrants.length === 5 ? '' : 's'}.</li>}
                </ul>
              )}
              {deniedPermissions.some(denial => denial.name) && <p>Use <code>resourceNames</code> to limit access to the listed objects.</p>}
              <div className="flex flex-wrap gap-3">
                <a className="text-accent-text hover:underline" href="https://github.com/skyhook-io/radar/blob/main/docs/gitops.md#action-permissions" target="_blank" rel="noopener noreferrer">Action permissions</a>
              </div>
            </div>
          </Collapse>
        </div>
      )}
      {pauseAction?.permissionCheckUnavailable && (
        <p className="text-[11px] text-theme-text-tertiary">Couldn't check your permissions. You can still try.</p>
      )}
    </>
  ) : undefined

  const headerFooter = detail && (hasExtraTruncatedMetadata || hasSelectorTruncated) ? (
    <p className="mt-1.5 text-[11px] text-theme-text-tertiary">
      {hasExtraTruncatedMetadata
        ? 'Some profile metadata lists were shortened to fit the response size limit.'
        : 'List shortened.'}
    </p>
  ) : undefined

  const tabItems = useMemo<readonly GitOpsDetailTabItem<SveltosProfileDetailTab>[]>(() => {
    const targetCount = detail && !detail.targetsNotEvaluated
      ? (detail.delivery.certainty === 'unknown' && totalTargetCount === 0
          ? 'Unknown'
          : deliveryIncomplete
            ? boundedCountLabel(totalTargetCount, true)
            : totalTargetCount)
      : undefined
    const items: GitOpsDetailTabItem<SveltosProfileDetailTab>[] = [
      { id: 'Clusters', label: 'Clusters', icon: Server, count: targetCount },
    ]
    if (isDryRun) {
      items.push({ id: 'Plan', label: 'Plan', icon: FileText })
    }
    items.push(
      { id: 'Config', label: 'Config', icon: SlidersHorizontal },
      { id: 'YAML', label: 'YAML', icon: FileCode2 },
    )
    return items
  }, [deliveryIncomplete, detail, isDryRun, totalTargetCount])

  const pinTarget = (ref: SveltosClusterRef, switchToTab?: SveltosProfileDetailTab) => {
    onSelectTarget?.(ref)
    if (switchToTab) setUserTab(switchToTab)
  }

  const openExplainForCluster = (preselect?: { apiKey: string; label: string }) => {
    if (preselect) setExplainPreselect(preselect)
    setExplainOpen(true)
  }

  const explainToolbarButton = (
    <button
      type="button"
      aria-expanded={explainOpen}
      onClick={() => setExplainOpen(value => !value)}
      className={clsx(
        'inline-flex items-center gap-1.5 rounded-md border px-2.5 py-1.5 text-xs font-medium transition-colors',
        explainOpen
          ? 'border-accent bg-accent-muted text-theme-text-primary'
          : 'border-theme-border bg-theme-surface text-theme-text-secondary hover:bg-theme-hover hover:text-theme-text-primary',
      )}
    >
      <HelpCircle className="h-3.5 w-3.5" aria-hidden />
      Explain targeting
    </button>
  )

  const targetListElement = detail ? (
    <SveltosTargetList
      heading={activeTab === 'Plan' ? 'Per-cluster plans' : undefined}
      autoExpandProblems={!planSameAcrossClusters}
      targets={targets}
      targetsTotal={targetsTotalProp ?? detail.targets.total}
      counts={detail.stateCounts}
      countsLowerBound={deliveryIncomplete}
      cleanup={cleanup ?? detail.cleanup}
      cleanupTotal={cleanupTotalProp ?? detail.cleanupTotal}
      cleanupTruncated={cleanupTruncatedProp ?? detail.cleanupTruncated}
      cleanupHasMore={cleanupHasMore}
      cleanupPageReset={cleanupPageReset}
      cleanupPageResetPaused={cleanupPageResetPaused}
      onLoadMoreCleanup={onLoadMoreCleanup}
      loadingMoreCleanup={loadingMoreCleanup}
      removalPreviews={removalPreviews ?? detail.removalPreviews}
      removalPreviewsTotal={removalPreviewsTotalProp ?? detail.removalPreviewsTotal}
      removalPreviewsTruncated={removalPreviewsTruncatedProp ?? detail.removalPreviewsTruncated}
      removalPreviewsHasMore={removalPreviewsHasMore}
      removalPreviewsPageReset={removalPreviewsPageReset}
      removalPreviewsPageResetPaused={removalPreviewsPageResetPaused}
      onLoadMoreRemovalPreviews={onLoadMoreRemovalPreviews}
      loadingMoreRemovalPreviews={loadingMoreRemovalPreviews}
      selectedTarget={isPlaceholderData ? undefined : selectedTargetEnvelope}
      targetsNotEvaluated={detail.targetsNotEvaluated}
      paused={detail.paused}
      loading={loading || planOverviewPending}
      hasMore={!isPlaceholderData && hasMore}
      pageReset={pageReset}
      pageResetPaused={pageResetPaused}
      onReloadPages={onReloadPages}
      limit={detail.targets.limit}
      onLoadMore={onLoadMore}
      loadingMore={loadingMore}
      query={query}
      onQueryChange={onQueryChange}
      stateFilter={stateFilter}
      onStateFilterChange={onStateFilterChange}
      targetSearchText={ref => adapter.resolveTargetMeta?.(ref)?.searchText}
      missingSelectedAction={
        <button
          type="button"
          onClick={() => openExplainForCluster()}
          className="text-xs font-medium text-accent-text hover:underline"
        >
          Explain targeting
        </button>
      }
      emptyState={
        <div className="flex flex-col items-start gap-2 rounded-xl border border-theme-border bg-theme-surface p-5 shadow-theme-sm">
          <p className="text-sm font-medium text-theme-text-primary">
            {detail.targetsNotEvaluated
              ? 'Paused · targets not evaluated'
              : 'No cluster matches this profile'}
          </p>
          <p className="text-xs text-theme-text-secondary">
            {detail.targetsNotEvaluated
              ? 'Sveltos has not evaluated which clusters match while this profile is paused.'
              : 'Check any registered cluster against this profile’s selector, cluster refs, and sets.'}
          </p>
          <button
            type="button"
            onClick={() => setExplainOpen(true)}
            className="mt-1 inline-flex items-center gap-1.5 rounded-md border border-theme-border bg-theme-elevated px-3 py-1.5 text-xs font-medium text-theme-text-primary hover:bg-theme-hover"
          >
            <HelpCircle className="h-3.5 w-3.5" aria-hidden />
            Explain targeting
          </button>
        </div>
      }
      renderTarget={(ref, target) => {
        const meta = adapter.resolveTargetMeta?.(ref, target)
        if (meta?.renderName) return meta.renderName(ref, target)
        if (isSveltosClusterTarget(ref)) {
          const clusterLink = adapter.resolveDetailLink?.({
            kind: ref.kind,
            group: ref.group,
            namespace: ref.namespace,
            name: ref.name,
          })
          return (
            <SveltosHostLinkElement link={clusterLink} className="text-accent-text hover:underline">
              {ref.namespace}/{ref.name}
            </SveltosHostLinkElement>
          )
        }
        return <SveltosTargetLink target={ref} onNavigate={openRef} />
      }}
      renderTargetDetails={adapter.resolveTargetMeta
        ? target => adapter.resolveTargetMeta?.(target.ref, target)?.renderDetails?.(target)
        : undefined}
      renderTargetSummary={adapter.onOpenResource
        ? target => target.summaryRef ? (
            <button
              type="button"
              onClick={() => adapter.onOpenResource!({
                kind: 'clustersummaries',
                group: SVELTOS_CONFIG_GROUP,
                namespace: target.summaryRef!.namespace ?? '',
                name: target.summaryRef!.name,
              })}
              className="inline-flex items-center gap-1 text-accent-text hover:underline"
            >
              <ExternalLink className="h-3 w-3" aria-hidden />
              Open ClusterSummary
            </button>
          ) : null
        : undefined}
      renderTargetEvidence={(target, { isOpen }) => (
        <SveltosProfileTargetEvidenceRow
          profile={{ kind, namespace, name }}
          dryRun={detail.syncMode === 'DryRun'}
          target={target}
          isOpen={isOpen}
          adapter={adapter}
        />
      )}
      renderCleanupSummary={adapter.onOpenResource
        ? record => (
            <button
              type="button"
              onClick={() => adapter.onOpenResource!({
                kind: 'clustersummaries',
                group: SVELTOS_CONFIG_GROUP,
                namespace: record.summaryRef.namespace ?? '',
                name: record.summaryRef.name,
              })}
              className="text-accent-text hover:underline"
            >
              {record.summaryRef.name}
            </button>
          )
        : undefined}
      selected={selectedTarget}
      onOpenDependency={(dependency, target) => openDependency(dependency, target)}
    />
  ) : null

  const renderRolloutHaltedMessage = (haltedRefs: SveltosClusterRef[]) => {
    const waitingCount = detail?.stateCounts?.waiting ?? detail?.delivery.counts.waiting ?? 0
    return (
      <span>
        Updates are failing on{' '}
        {haltedRefs.map((ref, index) => (
          <Fragment key={sveltosClusterKey(ref)}>
            {index > 0 && ', '}
            <button
              type="button"
              onClick={() => pinTarget(ref, 'Clusters')}
              className="font-semibold underline decoration-dotted underline-offset-2 hover:text-theme-text-primary"
            >
              {ref.namespace}/{ref.name}
            </button>
          </Fragment>
        ))}
        .
        {' '}
        {sveltosRolloutWaitingSentence(waitingCount)}
      </span>
    )
  }

  const afterChip = (adapter.contextChip || manager) ? (
    <span className="inline-flex flex-wrap items-center gap-2">
      {adapter.contextChip}
      {manager && (
        <ManagedByChip
          manager={manager}
          onOpen={adapter.onOpenOwner}
        />
      )}
    </span>
  ) : undefined

  const renderYamlViewer = (value: unknown, emptyTitle: string) =>
    rawYaml.loading ? (
      <PaneLoader label="Loading YAML…" className="h-48" />
    ) : rawYaml.error || !rawYaml.data ? (
      <AlertBanner
        variant="error"
        title={emptyTitle}
        message={rawYaml.error}
        className="mb-0"
      />
    ) : (
      <div className={adapter.sensitiveClassName}>
        <CodeViewer
          code={yaml.stringify(value, { lineWidth: 0 })}
          language="yaml"
          theme={adapter.codeTheme}
          showLineNumbers
        />
      </div>
    )

  return (
    <div className="flex h-full min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-theme-base">
      <GitOpsDetailHeader
        onNavigateRoot={() => {
          if (adapter.onNavigateBack) adapter.onNavigateBack()
          else window.location.assign(adapter.backHref)
        }}
        title={title}
        badges={headerBadges}
        toolLabel="Sveltos"
        kindLabel={expectedKind}
        afterChip={afterChip}
        freshness={detail?.delivery.lastApplied ? <>{isDryRun ? 'Last evaluated' : 'Last applied'} <TimeValue timestamp={detail.delivery.lastApplied} /></> : undefined}
        facts={headerFacts}
        actions={headerActions}
        footer={headerFooter}
      />

      {unsupportedNote ? (
        <div className="p-5">
          <AlertBanner
            variant="info"
            title="Sveltos profile details need a newer Radar"
            message={unsupportedNote}
          />
        </div>
      ) : loading && !detail ? (
        <PaneLoader label="Loading profile…" className="flex-1" />
      ) : tooLarge ? (
        <div className="flex flex-1 flex-col items-center justify-center gap-3 p-6 text-center">
          <AlertTriangle className="h-6 w-6 text-warning-text" aria-hidden />
          <div className="max-w-md space-y-1">
            <h2 className="text-sm font-semibold text-theme-text-primary">Profile detail too large to show</h2>
            <p className="text-xs text-theme-text-secondary">
              {tooLargeMessage || 'This profile detail exceeds Radar’s response size limit. Reduce the page size or narrow filters.'}
            </p>
            {namespaces.length > 0 && (
              <p className="text-xs text-theme-text-tertiary">Scope: {namespaces.join(', ')}</p>
            )}
          </div>
          <div className="flex flex-wrap items-center justify-center gap-2">
            {onReduceLimit && limit > REDUCED_LIMIT && (
              <button
                type="button"
                onClick={() => onReduceLimit(REDUCED_LIMIT)}
                className="rounded-md border border-theme-border bg-theme-elevated px-3 py-1.5 text-xs text-theme-text-primary hover:bg-theme-hover"
              >
                Load fewer targets ({REDUCED_LIMIT} per page)
              </button>
            )}
            {(query !== '' || stateFilter !== undefined) && (
              <button
                type="button"
                onClick={() => { onQueryChange(''); onStateFilterChange(undefined) }}
                className="rounded-md border border-theme-border bg-theme-elevated px-3 py-1.5 text-xs text-theme-text-secondary hover:bg-theme-hover hover:text-theme-text-primary"
              >
                Clear filters
              </button>
            )}
          </div>
        </div>
      ) : !detail ? (
        <div className="p-5">
          <AlertBanner
            variant="error"
            title="Could not read the Sveltos profile"
            message={error}
          />
        </div>
      ) : (
        <>
          {rolloutHaltedBy && rolloutHaltedBy.length > 0 && (
            <AlertBanner
              variant="alert"
              title="Rollout halted"
              message={renderRolloutHaltedMessage(rolloutHaltedBy)}
              className="shrink-0 rounded-none border-x-0 border-t-0"
            />
          )}
          {summaryCoverageNote && (
            <AlertBanner
              variant="warning"
              title="Partial ClusterSummary coverage"
              message={summaryCoverageNote}
              className="shrink-0 rounded-none border-x-0 border-t-0"
            />
          )}
          {(detail.paused || detail.pauseState === 'pause-requested' || detail.pauseState === 'resume-requested') && (
            <AlertBanner
              variant="info"
              title={pauseLabel ? `Reconciliation: ${pauseLabel}` : 'Profile paused'}
              message={[
                detail.specSummary.suspensionReason,
                detail.targetsNotEvaluated
                  ? 'Targets are not evaluated while paused.'
                  : 'Existing ClusterSummaries continue reconciling their last received spec until resumed.',
              ].filter(Boolean).join(' · ')}
              className="shrink-0 rounded-none border-x-0 border-t-0"
            />
          )}
          {detail.deletionTimestamp && (
            <AlertBanner
              variant="warning"
              title="Profile is terminating"
              message={
                detail.paused
                  ? 'This profile is paused while terminating. Resume it to let Sveltos finish cleanup.'
                  : cleanupTotal > 0
                    ? `Sveltos is cleaning up ${pluralize(cleanupTotal, 'cluster record')}.`
                    : 'Sveltos is deleting this profile and cleaning up managed resources.'
              }
              className="shrink-0 rounded-none border-x-0 border-t-0"
            />
          )}

          <GitOpsDetailTabBar
            tabs={tabItems}
            activeTab={activeTab}
            onTabChange={next => setUserTab(next)}
            ariaLabel="Profile view"
            right={explainToolbarButton}
          />

          <div className="min-h-0 min-w-0 flex-1 overflow-auto p-4">
            <SveltosProfileTargetingPanel
              open={explainOpen}
              onClose={() => setExplainOpen(false)}
              profile={{ kind, namespace, name }}
              preselected={explainPreselect}
              adapter={adapter}
            />
            <div className="space-y-4">
              {activeTab === 'Plan' && isDryRun && (
                <>
                  {totalTargetCount > 0 && planOverview.support !== 'unknown' && (
                    <div className={adapter.sensitiveClassName}>
                      <SveltosPlanOverview
                        groups={planOverview.groups}
                        omittedGroups={planOverview.omittedGroups}
                        unavailableCount={planOverview.unavailableCount}
                        loading={planOverview.loading}
                        error={planOverview.unsupportedNote ? undefined : planOverview.error}
                        unsupportedNote={planOverview.unsupportedNote}
                        truncated={planOverview.truncated}
                        onSelectTarget={ref => pinTarget(ref)}
                      />
                    </div>
                  )}
                  {targetListElement}
                </>
              )}

              {activeTab === 'Clusters' && (
                <>
                  <ProfileGlanceStrip
                    detail={detail}
                    stateFilter={stateFilter}
                    onSelectStateFilter={onStateFilterChange}
                  />
                  {adapter.targetListHeaderExtra}
                  {targetListElement}
                  {loadMoreError && (
                    <AlertBanner
                      variant="error"
                      title="Could not load more target clusters"
                      message={loadMoreError}
                    />
                  )}
                </>
              )}

              {activeTab === 'Config' && (
                <SveltosProfileConfigView
                  profile={detail}
                  onOpenResource={openRef}
                  onOpenDependency={dep => openDependency(dep)}
                  onSpecYamlOpenChange={setSpecYamlOpen}
                  renderSpecYaml={() => renderYamlViewer(rawYaml.data?.spec ?? {}, 'Could not read the Sveltos profile YAML')}
                />
              )}

              {activeTab === 'YAML' && renderYamlViewer(rawYaml.data, 'Could not read the Sveltos profile YAML')}
            </div>
          </div>
        </>
      )}
    </div>
  )
}

function SveltosProfileTargetingPanel({
  open,
  onClose,
  profile,
  preselected,
  adapter,
}: {
  open: boolean
  onClose: () => void
  profile: { kind: string; namespace: string; name: string }
  preselected?: { apiKey: string; label: string } | null
  adapter: SveltosHostAdapter
}) {
  const { panelId } = useDisclosure(open)
  const [selectedCandidate, setSelectedCandidate] = useState<{ apiKey: string; label: string } | null>(preselected ?? null)
  const [filter, setFilter] = useState('')
  const [prevPreselect, setPrevPreselect] = useState(preselected)
  if (preselected !== prevPreselect) {
    setPrevPreselect(preselected)
    if (preselected) setSelectedCandidate(preselected)
  }

  const useProfileCandidates = adapter.targetingAdapter.useProfileCandidates ?? useNoopProfileCandidates
  const useExplainTarget = adapter.targetingAdapter.useExplainTarget ?? useNoopExplainTarget

  const candidatesState = useProfileCandidates(filter, open)
  const candidates = useMemo(() => {
    if (candidatesState.error) return []
    return candidatesState.candidates
      .filter(ref => isSveltosClusterTarget(ref))
      .map(ref => ({
        apiKey: sveltosTargetApiKey(ref),
        label: sveltosTargetParam(ref),
        ref,
      }))
  }, [candidatesState.candidates, candidatesState.error])

  const selectedApiKey = selectedCandidate?.apiKey ?? ''
  const explainState = useExplainTarget(
    profile,
    selectedApiKey,
    open && Boolean(selectedApiKey) && candidatesState.support !== 'unsupported' && candidatesState.support !== 'unknown',
  )

  const unsupportedNote = candidatesState.unsupportedNote ?? explainState.unsupportedNote
  const options = useMemo(() => {
    if (!selectedCandidate) return candidates
    if (candidates.some(item => item.apiKey === selectedCandidate.apiKey)) return candidates
    return [selectedCandidate, ...candidates]
  }, [candidates, selectedCandidate])
  const candidatesTotal = candidatesState.total ?? candidates.length
  const candidatesTruncated = Boolean(candidatesState.truncated) || candidatesTotal > candidates.length
  const showFilter = candidatesTruncated || candidatesTotal > 50 || filter !== ''
  const isFiltering = Boolean(candidatesState.filtering)

  return (
    <Collapse open={open} id={panelId} unmountOnExit>
      <section className="mb-4 space-y-2.5 rounded-xl border border-theme-border bg-theme-surface p-4 shadow-theme-sm">
        <div className="flex items-center justify-between gap-2">
          <div className="flex items-center gap-1.5 text-sm font-medium text-theme-text-primary">
            <CollapseChevron open={open} className="h-4 w-4 text-theme-text-tertiary" />
            <span>Explain targeting</span>
          </div>
          <button
            type="button"
            onClick={onClose}
            className="text-xs text-theme-text-secondary hover:text-theme-text-primary"
          >
            Hide
          </button>
        </div>
        {unsupportedNote ? (
          <p role="status" className="text-xs text-theme-text-secondary">
            {unsupportedNote}
          </p>
        ) : candidatesState.support === 'unknown' ? (
          <PaneLoader label="Checking Radar support…" />
        ) : candidatesState.loading && candidates.length === 0 ? (
          <PaneLoader label="Loading cluster registrations…" />
        ) : candidatesState.error ? (
          <p role="status" className="text-xs text-theme-text-secondary">
            Radar couldn’t read cluster registrations.
          </p>
        ) : (
          <>
            {candidatesState.coverageNotice && (
              <p role="status" className="text-xs text-theme-text-secondary">
                {candidatesState.coverageNotice}
              </p>
            )}
            {candidates.length === 0 && !filter.trim() && !selectedCandidate && !isFiltering ? (
              <p className="text-xs text-theme-text-secondary">
                No readable cluster registrations outside Sveltos’ recorded targets.
              </p>
            ) : (
              <div className="flex flex-wrap items-center gap-2">
                {showFilter && (
                  <input
                    type="search"
                    aria-label="Filter cluster registrations"
                    placeholder="Filter clusters…"
                    value={filter}
                    onChange={event => setFilter(event.target.value)}
                    className="w-48 rounded-md border border-theme-border bg-theme-base px-2.5 py-1.5 text-xs text-theme-text-primary placeholder:text-theme-text-tertiary"
                  />
                )}
                <select
                  aria-label="Cluster to explain"
                  value={selectedApiKey}
                  onChange={event => {
                    const nextKey = event.target.value
                    if (!nextKey) {
                      setSelectedCandidate(null)
                      return
                    }
                    const picked = options.find(item => item.apiKey === nextKey)
                    setSelectedCandidate(picked ? { apiKey: picked.apiKey, label: picked.label } : { apiKey: nextKey, label: nextKey })
                  }}
                  className="max-w-full rounded-md border border-theme-border bg-theme-base px-2.5 py-1.5 text-xs text-theme-text-primary"
                >
                  <option value="">Choose a cluster</option>
                  {options.map(({ apiKey, label }) => (
                    <option key={apiKey} value={apiKey}>
                      {label}
                    </option>
                  ))}
                </select>
                {isFiltering && (
                  <span className="text-xs text-theme-text-secondary">Filtering…</span>
                )}
                {!isFiltering && candidatesTruncated && (
                  <span className="text-xs text-theme-text-secondary">Filter to find more clusters.</span>
                )}
                {!isFiltering && candidates.length === 0 && filter.trim() && (
                  <span className="text-xs text-theme-text-secondary">No clusters match the filter.</span>
                )}
              </div>
            )}
            {selectedApiKey &&
              (explainState.loading ? (
                <PaneLoader label="Checking targeting evidence…" />
              ) : explainState.error ? (
                <p role="status" className="text-xs text-theme-text-secondary">
                  {explainState.error || 'Radar couldn’t explain targeting for this cluster.'}
                </p>
              ) : (
                explainState.explanation && <SveltosTargetingEvidence explanation={explainState.explanation} />
              ))}
          </>
        )}
      </section>
    </Collapse>
  )
}
