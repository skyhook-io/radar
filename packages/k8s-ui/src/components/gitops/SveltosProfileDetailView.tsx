import { hasCoverageGap } from '../../utils/resource-coverage'
import { GitOpsPermissionDetails } from './GitOpsPermissionsDisclosure'
import type { ReactNode } from 'react'
import { Fragment, useId, useMemo, useState } from 'react'
import { AlertTriangle, ExternalLink, FileCode2, FileText, HelpCircle, Lock, Server, SlidersHorizontal } from 'lucide-react'
import { clsx } from 'clsx'
import yaml from 'yaml'
import { Badge } from '../ui/Badge'
import { CodeViewer } from '../ui/CodeViewer'
import { Collapse, useDisclosure } from '../ui/Collapse'
import { AlertBanner } from '../ui/drawer-components'
import { PaneLoader } from '../ui/PaneLoader'
import { TimeValue } from '../ui/ScheduleValue'
import { ManagedByChip } from '../shared/ManagedByChip'
import { SveltosTargetLink } from '../resources/renderers/SveltosRenderers'
import type { ResourceRef } from '../../types/core'
import { uniqueGitOpsPermissions } from '../../utils/gitops-permissions'
import { kindToPluralWithGroup } from '../../utils/navigation'
import { pluralize } from '../../utils/pluralize'
import { gapReasonText } from '../../utils/read-actions'
import { boundedCountLabel, resourceCoverageNotice, resourceNarrowedNotice } from '../../utils/resource-coverage'
import { GitOpsDetailFact, GitOpsDetailHeader, GitOpsDetailTabBar, type GitOpsDetailTabItem } from './GitOpsDetailHeader'
import { SveltosRefreshNotice, SveltosRetryButton } from './SveltosRefreshNotice'
import { SveltosProfileConfigView } from './SveltosProfileConfigView'
import { SveltosPlanOverview, SveltosTargetEvidence } from './SveltosTargetEvidence'
import { summarizeUnhealthyWorkloadHealth } from './workload-health'
import { SveltosTargetList } from './SveltosTargetList'
import { SveltosTargetingEvidence } from './SveltosTargetingEvidence'
import {
  SVELTOS_CONFIG_GROUP,
  SVELTOS_STATE_TONE,
  formatSveltosChartLabel,
  formatSveltosCompactTargets,
  isSveltosClusterTarget,
  parseSveltosTargetParam,
  sveltosClusterKey,
  sveltosTargetLabel,
  sveltosRolloutWaitingSentence,
  formatSveltosTargetParam,
  sveltosPageTruncated,
} from './sveltos-display'
import type {
  SveltosRef,
  SveltosProfileDetail,
  SveltosTargetDetail,
  SveltosTargetState,
} from '../../types/sveltos'
import {
  SveltosHostLinkElement,
  createHostAppliedChartRenderer,
  createHostAppliedResourceRenderer,
  type SveltosProfileDetailHost,
} from './sveltos-host-adapter'

export type SveltosProfileDetailTab = 'Clusters' | 'Plan' | 'Config' | 'YAML'


const PROFILE_FACTS_TRUNCATED_SECTIONS = new Set([
  'specSummary.clusterSelector.matchLabels',
  'specSummary.clusterSelector.matchExpressions',
  'specSummary.clusterRefs',
  'specSummary.setRefs',
  'dependsOn',
])

export interface SveltosProfileDetailViewProps {
  initialConfig?: boolean
  kind: string
  namespace: string
  name: string
  namespaces?: readonly string[]
  detail?: SveltosProfileDetail
  targets: SveltosTargetDetail[]
  targetsTotal?: number
  selectedTarget?: string
  onSelectTarget?: (ref: SveltosRef) => void
  loading?: boolean
  isPlaceholderData?: boolean
  error?: string
  readErrorTitle?: string
  onReadRetry?: () => void
  readErrorAction?: ReactNode
  refreshError?: { message: string; lastUpdatedAt?: number; onRetry?: () => void }
  unsupportedNote?: ReactNode
  tooLarge?: boolean
  limit: number
  hasMore?: boolean
  onLoadMore?: () => void
  loadingMore?: boolean
  pageReset?: boolean
  loadMoreError?: string
  writeRefreshNotice?: {
    outcomeMessage: string
    errorMessage: string
    onReload: () => void
  }
  query: string
  onQueryChange: (q: string) => void
  stateFilter?: SveltosTargetState
  onStateFilterChange: (state: SveltosTargetState | undefined) => void
  host: SveltosProfileDetailHost
}

function SveltosProfileTargetEvidenceRow({
  profile,
  dryRun,
  target,
  isOpen,
  host,
}: {
  profile: { kind: string; namespace: string; name: string }
  dryRun: boolean
  target: SveltosTargetDetail
  isOpen: boolean
  host: SveltosProfileDetailHost
}) {
  const alreadyLoaded = target.applied !== undefined || target.plan !== undefined
  const evidence = host.useTargetEvidence(profile, target.ref, {
    enabled: !alreadyLoaded && isOpen,
    isOpen,
    dryRun,
    targetDetail: target,
  })
  const resolved = evidence.target ?? target
  const targetMeta = host.resolveTargetMeta?.(target.ref, resolved)
  const isHistorical = Boolean(resolved.historical || resolved.applied?.historical)
  const renderAppliedResource = isHistorical ? undefined : createHostAppliedResourceRenderer(host, target.ref)
  const renderAppliedChart = isHistorical ? undefined : createHostAppliedChartRenderer(host, target.ref)

  return (
    <div className="space-y-2">
      {targetMeta?.renderWorkloadHealth?.(resolved)}
      <div className={dryRun ? host.sensitiveClassName : undefined}>
        <SveltosTargetEvidence
          dryRun={dryRun}
          applied={resolved.applied}
          plan={resolved.plan}
          loading={!alreadyLoaded && Boolean(evidence.loading)}
          error={evidence.error}
          onRetry={evidence.onRetry}
          renderAppliedResource={renderAppliedResource}
          renderAppliedChart={renderAppliedChart}
        />
      </div>
    </div>
  )
}

function isAwaitingEvaluation(detail: SveltosProfileDetail): boolean {
  return Boolean(detail.targetsNotEvaluated) && detail.pauseState === 'resume_requested'
}

export function SveltosProfileDetailView({
  kind,
  namespace,
  name,
  namespaces = [],
  detail,
  targets,
  targetsTotal: targetsTotalProp,
  selectedTarget,
  onSelectTarget,
  loading = false,
  isPlaceholderData = false,
  error,
  readErrorTitle,
  onReadRetry,
  readErrorAction,
  refreshError,
  unsupportedNote,
  tooLarge = false,
  limit,
  initialConfig,
  hasMore = false,
  onLoadMore,
  loadingMore = false,
  pageReset = false,
  loadMoreError,
  writeRefreshNotice,
  query,
  onQueryChange,
  stateFilter,
  onStateFilterChange,
  host,
}: SveltosProfileDetailViewProps) {
  const [userTab, setUserTab] = useState<SveltosProfileDetailTab | null>(initialConfig ? 'Config' : null)
  const [specYamlOpen, setSpecYamlOpen] = useState(false)
  const [showHelmConfig, setShowHelmConfig] = useState(Boolean(initialConfig))
  const [explainOverride, setExplainOverride] = useState<{ target?: string; open: boolean }>()
  const explainOpen = explainOverride?.target === selectedTarget && explainOverride
    ? explainOverride.open
    : Boolean(!isPlaceholderData && selectedTarget && detail?.selectedTarget?.membership === 'not_targeted')

  const expectedKind = kind === 'clusterprofiles' ? 'ClusterProfile' : 'Profile'
  const isDryRun = detail?.syncMode === 'DryRun'
  const activeTab: SveltosProfileDetailTab = userTab === 'Config' || userTab === 'YAML'
    ? userTab : isDryRun ? 'Plan' : 'Clusters'

  const rawYaml = host.useRawYaml((activeTab === 'YAML' || (activeTab === 'Config' && specYamlOpen)) && Boolean(detail))

  const totalTargetCount = detail?.delivery?.counts.total ?? 0
  const planOverviewEnabled = Boolean(detail && activeTab === 'Plan' && isDryRun &&
    (totalTargetCount > 0 || (detail.removalPreviews?.total ?? 0) > 0))
  const planOverview = host.usePlanOverview(planOverviewEnabled)
  const planGroups = planOverview.data?.planOverview
  const planSummaries = useMemo(() => new Map(
    planGroups?.items.flatMap(group => group.targets.items.map(target => [sveltosClusterKey(target), group.summary] as const)),
  ), [planGroups])

  const pausePermissionsId = useId()
  const pauseAction = host.pauseAction
  const pauseDisabledReason = pauseAction?.disabledReason
  const deniedPermissions = useMemo(
    () => uniqueGitOpsPermissions([...(pauseAction?.deniedPermissions ?? [])]),
    [pauseAction?.deniedPermissions],
  )
  const bindingKind = expectedKind === 'ClusterProfile' ? 'ClusterRoleBinding' : 'RoleBinding'

  const openRef = host.onOpenResource
    ? (ref: ResourceRef) =>
        host.onOpenResource!({
          kind: kindToPluralWithGroup(ref.kind, ref.group ?? ''),
          namespace: ref.namespace,
          name: ref.name,
          group: ref.group,
        })
    : undefined

  const dependencyLink = (dependency: string, target?: SveltosRef) => host.resolveDetailLink({
    kind: expectedKind,
    group: SVELTOS_CONFIG_GROUP,
    namespace,
    name: dependency,
    target: target ? formatSveltosTargetParam(target) : undefined,
  })

  const summariesCoverage = detail?.coverage?.clustersummaries
  const summaryCoverageNote = useMemo(() => {
    if (!hasCoverageGap(summariesCoverage)) {
      return detail?.partial ? "Radar couldn't read all supporting Sveltos data. Delivery details may be incomplete." : undefined
    }
    const gaps = summariesCoverage && 'gaps' in summariesCoverage ? summariesCoverage.gaps : []
    const narrowed = summariesCoverage && 'narrowedBy' in summariesCoverage ? (summariesCoverage.narrowedBy ?? []) : []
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
  const pauseLabel = detail?.reconciliationLabel
  const unreconciledDrift = detail?.delivery?.driftTargets ?? 0
  const rolloutHaltedBy = detail?.delivery?.rolloutHaltedBy
  const cleanupTotal = detail?.cleanup?.total ?? 0
  const title = namespace ? `${namespace}/${name}` : name

  const deliveryIncomplete = Boolean(
    detail?.delivery && detail.delivery.certainty !== 'exact',
  )
  const rollupBadgeLabel = detail?.delivery?.badgeLabel
  const showingRollupBadge = Boolean(rollupBadgeLabel && !detail?.targetsNotEvaluated && !detail?.deletionTimestamp)
  const healthScopeKey = JSON.stringify([kind, namespace, name, detail?.uid, detail?.context, namespaces])
  const [unfiltered, setUnfiltered] = useState<{ key: string; targets: SveltosTargetDetail[]; hasMore: boolean }>()
  const useCurrentTargets = Boolean(detail && !query?.trim() && !stateFilter && !isPlaceholderData)
  if (useCurrentTargets && (unfiltered?.key !== healthScopeKey || unfiltered.targets !== targets || unfiltered.hasMore !== hasMore)) {
    setUnfiltered({ key: healthScopeKey, targets, hasMore })
  }
  const healthTargets = useCurrentTargets ? targets : unfiltered?.key === healthScopeKey ? unfiltered.targets : []
  const healthHasMore = useCurrentTargets ? hasMore : unfiltered?.key === healthScopeKey && unfiltered.hasMore
  const visibleHealth = healthTargets.flatMap(target => {
    const health = host.resolveTargetMeta?.(target.ref, target)?.workloadHealth
    return health ? [health] : []
  })
  const unhealthySummary = summarizeUnhealthyWorkloadHealth(visibleHealth)
  const unhealthy = unhealthySummary.count
  const headerBadges = detail ? (
    <>
      {showingRollupBadge && rollupBadgeLabel && detail.delivery && (
        <Badge severity={detail.delivery.badgeSeverity} size="sm">{rollupBadgeLabel}</Badge>
      )}
      {unhealthy > 0 && <Badge severity="warning" size="sm">{boundedCountLabel(unhealthy, healthHasMore || deliveryIncomplete)} with unhealthy workloads</Badge>}
      {!deliveryIncomplete && !healthHasMore && visibleHealth.length > 0 && unhealthy === 0 && visibleHealth.length === totalTargetCount &&
        visibleHealth.every(health => health.level === 'healthy') && <Badge severity="success" size="sm">Workloads healthy</Badge>}
      {isDryRun && !(showingRollupBadge && rollupBadgeLabel === 'Dry run') && (
        <Badge severity="neutral" size="sm">Dry run</Badge>
      )}
      {Boolean(rolloutHaltedBy?.length) && !(showingRollupBadge && rollupBadgeLabel === 'Rollout delayed') && (
        <Badge severity="alert" size="sm">Rollout delayed</Badge>
      )}
      {unreconciledDrift > 0 && !(showingRollupBadge && rollupBadgeLabel === 'Drifted') && (
        <Badge severity="warning" size="sm">
          {unreconciledDrift === 1 ? '1 drifted' : `${unreconciledDrift} drifted`}
        </Badge>
      )}
      {pauseLabel && pauseLabel !== (showingRollupBadge ? rollupBadgeLabel : undefined) && (
        <Badge severity={SVELTOS_STATE_TONE.paused.badge} size="sm">{pauseLabel}</Badge>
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

  const headerTargets = detail && formatSveltosCompactTargets(detail)
  const headerChart = detail?.specSummary.helmCharts?.items[0] ?? detail?.source
  const headerSourceSummary = detail
    ? ((headerChart && formatSveltosChartLabel(headerChart)) ||
        (detail.source?.count
          ? `${pluralize(detail.source.count, 'source')}${detail.source.kinds?.length ? ` (${detail.source.kinds.join(', ')})` : ''}`
          : detail.source?.label))
    : undefined
  const headerModeNote = isDryRun ? 'Dry run · preview only' : detail?.modeNote?.text
  const hasHeaderFacts = Boolean(
    detail && (headerTargets || headerSourceSummary || headerModeNote || (detail.dependsOn && detail.dependsOn.length > 0)),
  )

  const headerFacts = hasHeaderFacts && detail ? (
    <div className="flex min-w-0 flex-[1_1_28rem] flex-wrap items-center gap-x-3 gap-y-1 text-[11px] text-theme-text-tertiary">
      {headerTargets && <GitOpsDetailFact label="Targets" value={headerTargets} />}
      {headerSourceSummary && <GitOpsDetailFact label="Deploys" value={headerSourceSummary} />}
      {headerModeNote && <GitOpsDetailFact label="Mode" value={headerModeNote} />}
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

  const headerActions = detail || (!loading && tooLarge) ? (
    <>
      <div className="flex flex-wrap items-center justify-end gap-2">
        {detail && (pauseDisabledReason && deniedPermissions.length > 0 ? (
          <>
            <button
              type="button"
              popoverTarget={pausePermissionsId}
              onClick={event => {
                const panel = document.getElementById(pausePermissionsId)
                if (!panel) return
                const anchor = event.currentTarget.getBoundingClientRect()
                const gutter = 16
                const width = Math.min(512, window.innerWidth - 2 * gutter)
                panel.style.top = `${anchor.bottom + 8}px`
                panel.style.left = `${Math.max(gutter, anchor.right - width)}px`
              }}
              aria-disabled="true"
              aria-label={detail.pauseAnnotationPresent ? 'Resume (read-only)' : 'Pause (read-only)'}
              className="inline-flex items-center gap-1.5 whitespace-nowrap rounded-md border border-theme-border bg-theme-elevated px-2.5 py-1.5 text-xs font-medium text-theme-text-tertiary hover:text-theme-text-secondary focus-visible:outline focus-visible:outline-accent"
            >
              <Lock className="h-3.5 w-3.5" aria-hidden />
              {detail.pauseAnnotationPresent ? 'Resume' : 'Pause'}
            </button>
            <div id={pausePermissionsId} popover="auto"
              className="fixed inset-auto m-0 w-[min(512px,calc(100vw-2rem))] rounded-lg border border-theme-border bg-theme-raised p-3 shadow-theme-md">
              <GitOpsPermissionDetails reasons={[pauseDisabledReason]} permissions={deniedPermissions} bindingKind={bindingKind} />
            </div>
          </>
        ) : pauseAction?.renderControl(detail))}
        {host.onOpenResource && (
          <button
            type="button"
            onClick={() => host.onOpenResource!({ kind, group: SVELTOS_CONFIG_GROUP, namespace, name })}
            className="inline-flex shrink-0 items-center gap-1.5 rounded-md border border-theme-border bg-theme-surface px-2.5 py-1.5 text-xs font-medium text-theme-text-secondary transition-colors hover:bg-theme-hover hover:text-theme-text-primary"
          >
            <ExternalLink className="h-3.5 w-3.5" aria-hidden />
            Open resource
          </button>
        )}
      </div>
      {detail && pauseAction?.permissionCheckUnavailable && (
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
    const targetCount = detail?.delivery && !detail.targetsNotEvaluated
      ? (detail.delivery.certainty === 'unknown' && totalTargetCount === 0
          ? 'Unknown'
          : deliveryIncomplete
            ? boundedCountLabel(totalTargetCount, true)
            : totalTargetCount)
      : undefined
    const items: GitOpsDetailTabItem<SveltosProfileDetailTab>[] = [
      isDryRun
        ? { id: 'Plan', label: 'Plan', icon: FileText, count: targetCount }
        : { id: 'Clusters', label: 'Clusters', icon: Server, count: targetCount },
    ]
    items.push(
      { id: 'Config', label: 'Config', icon: SlidersHorizontal },
      { id: 'YAML', label: 'YAML', icon: FileCode2 },
    )
    return items
  }, [deliveryIncomplete, detail, isDryRun, totalTargetCount])

  const pinTarget = (ref: SveltosRef, switchToTab?: SveltosProfileDetailTab) => {
    onSelectTarget?.(ref)
    if (switchToTab) setUserTab(switchToTab)
  }

  const explainToolbarButton = (
    <button
      type="button"
      aria-expanded={explainOpen}
      onClick={() => setExplainOverride({ target: selectedTarget, open: !explainOpen })}
      className={clsx(
        'inline-flex items-center gap-1.5 rounded-md border px-2.5 py-1.5 text-xs font-medium transition-colors',
        explainOpen
          ? 'border-accent bg-accent-muted text-theme-text-primary'
          : 'border-theme-border bg-theme-surface text-theme-text-secondary hover:bg-theme-hover hover:text-theme-text-primary',
      )}
    >
      <HelpCircle className="h-3.5 w-3.5" aria-hidden />
      {explainOpen ? 'Hide targeting explanation' : 'Explain targeting'}
    </button>
  )

  const explainInEmptyState = (activeTab === 'Clusters' || activeTab === 'Plan') && totalTargetCount === 0 && targets.length === 0 && !query && !stateFilter
  const explainPanel = (
    <SveltosProfileTargetingPanel
      key={selectedTarget}
      initialTarget={selectedTarget}
      open={explainOpen}
      profile={{ kind, namespace, name }}
      host={host}
    />
  )
  const targetListElement = detail ? (
    <SveltosTargetList
      heading={isDryRun ? 'Per-cluster plans' : undefined}
      showHealth={!isDryRun}
      getPlanSummary={isDryRun ? row => planSummaries.get(sveltosClusterKey(row.ref)) : undefined}
      openRolloutBlocker={onSelectTarget && rolloutHaltedBy?.length === 1 ? () => pinTarget(rolloutHaltedBy[0], 'Clusters') : undefined}
      openHelmConfig={detail.specSummary?.helmCharts?.items.length ? () => {
        setUserTab('Config')
        setShowHelmConfig(true)
      } : undefined}
      targets={targets}
      targetsTotal={targetsTotalProp ?? detail.targets?.total}
      counts={detail.stateCounts}
      unfilteredTotal={totalTargetCount}
      deliverySummary={detail.targetsNotEvaluated ? 'Targets not evaluated' : isDryRun
        ? undefined
        : detail.delivery?.certainty === 'unknown' || (deliveryIncomplete && !detail.delivery?.counts.delivered) ? 'Delivery unknown'
        : `${boundedCountLabel(detail.delivery?.counts.delivered ?? 0, deliveryIncomplete)} of ${boundedCountLabel(totalTargetCount, deliveryIncomplete)} delivered`}
      unhealthySummary={{ ...unhealthySummary, lowerBound: healthHasMore || deliveryIncomplete }}
      workloadHealthUnavailableReason={host.resolveTargetMeta || isDryRun ? undefined : 'Managed workload health requires Radar Hub.'}
      getWorkloadHealth={row => host.resolveTargetMeta?.(row.ref, row)?.workloadHealth}
      resolveConflictLink={owner => host.resolveDetailLink({ ...owner, namespace: owner.namespace ?? '' })}
      countsLowerBound={deliveryIncomplete}
      limit={limit}
      cleanup={detail.cleanup?.items ?? []}
      cleanupTotal={cleanupTotal}
      cleanupTruncated={sveltosPageTruncated(detail.cleanup)}
      removalPreviews={detail.removalPreviews?.items}
      removalPreviewsTotal={detail.removalPreviews?.total}
      selectedTarget={isPlaceholderData ? undefined : detail.selectedTarget}
      targetsNotEvaluated={detail.targetsNotEvaluated}
      paused={detail.paused}
      loading={loading}
      hasMore={!isPlaceholderData && hasMore}
      pageReset={pageReset}
      loadMoreError={loadMoreError}
      onLoadMore={onLoadMore}
      loadingMore={loadingMore}
      query={query}
      onQueryChange={onQueryChange}
      stateFilter={stateFilter}
      onStateFilterChange={onStateFilterChange}
      emptyState={
        <div className="flex flex-col items-start gap-2 rounded-xl border border-theme-border bg-theme-surface p-5 shadow-theme-sm">
          <p className="text-sm font-medium text-theme-text-primary">
            {detail.targetsNotEvaluated
              ? isAwaitingEvaluation(detail) ? 'Resume requested · targets not evaluated yet' : 'Paused · targets not evaluated'
              : detail.delivery?.certainty !== 'exact' || namespaces.length > 0
                ? 'No targets visible in this scope'
                : 'No cluster matches this profile'}
          </p>
          <p className="text-xs text-theme-text-secondary">
            {detail.targetsNotEvaluated
              ? isAwaitingEvaluation(detail)
                ? 'Sveltos has not evaluated which clusters match since the resume was requested.'
                : 'Sveltos has not evaluated which clusters match while this profile is paused.'
              : 'Check any registered cluster against this profile’s selector, cluster refs, and sets.'}
          </p>
          {explainInEmptyState && explainToolbarButton}
        </div>
      }
      renderTarget={(ref, target) => {
        const meta = host.resolveTargetMeta?.(ref, target)
        if (meta?.renderName) return meta.renderName()
        if (ref.kind && isSveltosClusterTarget(ref)) {
          const clusterLink = host.resolveDetailLink({
            kind: ref.kind,
            group: ref.group,
            namespace: ref.namespace,
            name: ref.name,
          })
          return (
            <SveltosHostLinkElement link={clusterLink} className="block min-w-0 truncate text-accent-text hover:underline">
              {ref.namespace}/{ref.name}
            </SveltosHostLinkElement>
          )
        }
        return <SveltosTargetLink target={ref} onNavigate={openRef} />
      }}
      renderTargetDetails={host.resolveTargetMeta
        ? target => host.resolveTargetMeta?.(target.ref, target)?.renderDetails?.(target)
        : undefined}
      renderTargetSummary={host.onOpenResource
        ? target => target.summaryRef ? (
            <button
              type="button"
              onClick={() => host.onOpenResource!({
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
          host={host}
        />
      )}
      renderCleanupSummary={host.onOpenResource
        ? record => (
            <button
              type="button"
              onClick={() => host.onOpenResource!({
                kind: 'clustersummaries',
                group: SVELTOS_CONFIG_GROUP,
                namespace: record.summaryRef!.namespace ?? '',
                name: record.summaryRef!.name,
              })}
              className="text-accent-text hover:underline"
            >
              {record.summaryRef!.name}
            </button>
          )
        : undefined}
      selected={selectedTarget}
      selectedTargetName={detail.selectedTarget && host.resolveTargetMeta?.(detail.selectedTarget.ref)?.displayName}
      resolveDependencyLink={dependencyLink}
    />
  ) : null

  const renderRolloutHaltedMessage = (haltedRefs: SveltosRef[]) => {
    const waitingCount = detail?.stateCounts?.waiting ?? detail?.delivery?.counts.waiting ?? 0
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
              {sveltosTargetLabel(ref, host.resolveTargetMeta?.(ref)?.displayName)}
            </button>
          </Fragment>
        ))}
        .
        {' '}
        {sveltosRolloutWaitingSentence(waitingCount)}
        {detail?.maxUpdate && <> Max update: {detail.maxUpdate}. Waiting targets can start when a rollout slot frees up.</>}
      </span>
    )
  }

  const afterChip = (host.contextChip || manager) ? (
    <span className="inline-flex flex-wrap items-center gap-2">
      {host.contextChip}
      {manager && (
        <ManagedByChip
          manager={manager}
          onOpen={host.onOpenOwner}
        />
      )}
    </span>
  ) : undefined

  const renderYamlViewer = (value: unknown, emptyTitle: string) =>
    rawYaml.loading && !rawYaml.data ? (
      <PaneLoader label="Loading YAML…" className="h-48" />
    ) : !rawYaml.data ? (
      <AlertBanner
        variant="error"
        title={emptyTitle}
        message={rawYaml.error}
        action={rawYaml.onRetry && <SveltosRetryButton onRetry={rawYaml.onRetry} />}
        className="mb-0"
      />
    ) : (
      <div className={host.sensitiveClassName}>
        {rawYaml.error && <SveltosRefreshNotice message={rawYaml.error} onRetry={rawYaml.onRetry} />}
        <CodeViewer
          code={yaml.stringify(value, { lineWidth: 0 })}
          language="yaml"
          theme={host.codeTheme}
          showLineNumbers
        />
      </div>
    )

  return (
    <div className="flex h-full min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-theme-base">
      <GitOpsDetailHeader
        onNavigateRoot={host.onNavigateBack}
        title={title}
        badges={headerBadges}
        toolLabel="Sveltos"
        kindLabel={expectedKind}
        afterChip={afterChip}
        freshness={detail?.delivery?.lastAppliedTime ? <>{isDryRun ? 'Last evaluated' : 'Last applied'} <TimeValue timestamp={detail.delivery.lastAppliedTime} /></> : undefined}
        facts={headerFacts}
        actions={headerActions}
        footer={headerFooter}
      />

      {!detail && unsupportedNote ? (
        <div className="p-5">
          <AlertBanner
            variant="info"
            title="Sveltos profile details need a newer Radar"
            message={unsupportedNote}
          />
        </div>
      ) : loading && !detail ? (
        <PaneLoader label="Loading profile…" className="flex-1" />
      ) : !detail && tooLarge ? (
        <div className="flex flex-1 flex-col items-center justify-center gap-3 p-6 text-center">
          <AlertTriangle className="h-6 w-6 text-warning-text" aria-hidden />
          <div className="max-w-md space-y-1">
            <h2 className="text-sm font-semibold text-theme-text-primary">Profile detail too large to show</h2>
            <p className="text-xs text-theme-text-secondary">
              This profile exceeds Radar’s response size limit.
            </p>
            {namespaces.length > 0 && (
              <p className="text-xs text-theme-text-tertiary">Scope: {namespaces.join(', ')}</p>
            )}
          </div>
          <div className="flex flex-wrap items-center justify-center gap-2">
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
            variant="warning"
            title={readErrorTitle ?? 'Could not read the Sveltos profile'}
            message={error}
            action={readErrorAction ?? (onReadRetry && <SveltosRetryButton onRetry={onReadRetry} />)}
          />
        </div>
      ) : (
        <>
          {refreshError && (
            <div className="px-4 py-2"><SveltosRefreshNotice {...refreshError} /></div>
          )}
          {writeRefreshNotice && (
            <AlertBanner
              variant="info"
              title={writeRefreshNotice.outcomeMessage}
              message={
                <span className="inline-flex flex-wrap items-center gap-2">
                  <span>Could not refresh profile details: {writeRefreshNotice.errorMessage}</span>
                  <button
                    type="button"
                    onClick={writeRefreshNotice.onReload}
                    className="font-medium text-accent-text hover:underline"
                  >
                    Reload
                  </button>
                </span>
              }
              className="shrink-0 rounded-none border-x-0 border-t-0"
            />
          )}
          {rolloutHaltedBy && rolloutHaltedBy.length > 0 && (
            <AlertBanner
              variant="alert"
              title="Rollout delayed"
              message={renderRolloutHaltedMessage(rolloutHaltedBy)}
              className="shrink-0 rounded-none border-x-0 border-t-0"
            />
          )}
          {summaryCoverageNote && (
            <AlertBanner
              variant="warning"
              title={hasCoverageGap(summariesCoverage) ? "Partial ClusterSummary coverage" : "Partial Sveltos coverage"}
              message={summaryCoverageNote}
              className="shrink-0 rounded-none border-x-0 border-t-0"
            />
          )}
          {(detail.paused || detail.pauseState === 'pause_requested' || detail.pauseState === 'resume_requested') && (
            <AlertBanner
              variant="info"
              title={pauseLabel ? `Reconciliation: ${pauseLabel}` : 'Profile paused'}
              message={[
                detail.suspensionReason,
                detail.pauseState === 'paused' && 'Previously deployed resources stay in place.',
                detail.targetsNotEvaluated && 'Sveltos has yet to report targets.',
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
                  ? 'The terminating profile has a pause request or a reported suspension.'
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
            onTabChange={next => { setShowHelmConfig(false); setUserTab(next) }}
            ariaLabel="Profile view"
            right={explainInEmptyState ? undefined : explainToolbarButton}
          />

          <div className="min-h-0 min-w-0 flex-1 overflow-auto p-4">
            {!explainInEmptyState && explainPanel}
            <div className="space-y-4">
              {activeTab === 'Plan' && isDryRun && (
                <>
                  {planOverviewEnabled && (
                    <div className={host.sensitiveClassName}>
                      <SveltosPlanOverview
                        groups={planGroups?.items}
                        omittedGroups={planGroups && planGroups.total - planGroups.items.length}
                        unavailableCount={planOverview.data?.planUnavailableCount}
                        loading={planOverview.loading}
                        error={planOverview.error}
                        onRetry={planOverview.onRetry}
                        truncated={planOverview.data?.evidenceTruncated}
                        onSelectTarget={ref => pinTarget(ref)}
                        targetName={ref => host.resolveTargetMeta?.(ref)?.displayName}
                      />
                    </div>
                  )}
                  {planGroups?.items.some(group => group.previewState === 'would_conflict' ||
                    (group.actionCounts?.conflict ?? 0) > 0) ? (
                    <p className="text-xs text-theme-text-secondary">
                      Resolve the overlap before leaving dry run. Change the conflicting declaration, the profile’s targets, or its tier in the profile’s source.
                      {' '}<button type="button" className="text-accent-text hover:underline" onClick={() => setUserTab('Config')}>Review Config</button>
                    </p>
                  ) : planGroups?.items.some(group => group.previewState === 'changes') &&
                    planGroups.items.every(group => group.previewState === 'changes' || group.previewState === 'clean') &&
                    !sveltosPageTruncated(planGroups) && !planOverview.data?.evidenceTruncated && !planOverview.data?.planUnavailableCount && (
                    <p className="text-xs text-theme-text-secondary">
                      To deliver these changes, update <code>spec.syncMode</code> in the profile’s source.
                      {' '}<button type="button" className="text-accent-text hover:underline" onClick={() => setUserTab('Config')}>Review sync mode in Config</button>
                    </p>
                  )}
                  {targetListElement}
                </>
              )}

              {activeTab === 'Clusters' && targetListElement}

              {activeTab === 'Config' && (
                <SveltosProfileConfigView
                  profile={detail}
                  showHelmConfig={showHelmConfig}
                  onOpenResource={openRef}
                  resolveDependencyLink={dependencyLink}
                  onSpecYamlOpenChange={setSpecYamlOpen}
                  renderSpecYaml={() => renderYamlViewer(rawYaml.data?.spec ?? {}, 'Could not read the Sveltos profile YAML')}
                />
              )}

              {activeTab === 'YAML' && renderYamlViewer(rawYaml.data, 'Could not read the Sveltos profile YAML')}
            </div>
            {explainInEmptyState && <div className="mt-4">{explainPanel}</div>}
          </div>
        </>
      )}
    </div>
  )
}

function SveltosProfileTargetingPanel({
  open,
  initialTarget,
  profile,
  host,
}: {
  open: boolean
  initialTarget?: string
  profile: { kind: string; namespace: string; name: string }
  host: SveltosProfileDetailHost
}) {
  const { panelId } = useDisclosure(open)
  const [selectedCandidate, setSelectedCandidate] = useState<(SveltosRef & { key: string }) | undefined>(
    () => parseSveltosTargetParam(initialTarget),
  )
  const [filter, setFilter] = useState('')

  const candidatesState = host.useProfileCandidates(filter, open)
  const candidates = useMemo(() => {
    return (candidatesState.data?.items ?? [])
      .filter(ref => isSveltosClusterTarget(ref))
      .map(ref => ({ ...ref, key: formatSveltosTargetParam(ref) }))
  }, [candidatesState.data?.items])
  const { sveltosclusters, clusters } = candidatesState.data?.coverage ?? {}
  const coverageNotice =
    resourceCoverageNotice(sveltosclusters, 'cluster registrations') ??
    resourceNarrowedNotice(sveltosclusters) ??
    resourceCoverageNotice(clusters, 'Cluster API clusters') ??
    resourceNarrowedNotice(clusters)

  const selectedApiKey = selectedCandidate?.key ?? ''
  const explainState = host.useExplainTarget(
    profile,
    selectedApiKey,
    open && Boolean(selectedApiKey),
  )

  const explainedTarget = explainState.explanation?.ref
  const options = useMemo(() => {
    if (!selectedCandidate) return candidates
    if (candidates.some(item => item.key === selectedCandidate.key)) return candidates
    return [selectedCandidate, ...candidates]
  }, [candidates, selectedCandidate])
  const candidatesTotal = candidatesState.data?.total ?? 0
  const candidatesTruncated = candidatesTotal > candidates.length
  const showFilter = candidatesTruncated || candidatesTotal > 50 || filter !== ''
  const isFiltering = Boolean(candidatesState.filtering)

  return (
    <Collapse open={open} id={panelId} unmountOnExit>
      <section className="mb-4 space-y-2.5 rounded-xl border border-theme-border bg-theme-surface p-4 shadow-theme-sm">
        <h2 className="text-sm font-medium text-theme-text-primary">Explain targeting</h2>
        {candidatesState.loading && !candidatesState.data ? (
          <PaneLoader label="Loading cluster registrations…" />
        ) : candidatesState.error && !candidatesState.data ? (
          <p role="status" className="text-xs text-theme-text-secondary">
            {candidatesState.error}{' '}<SveltosRetryButton onRetry={candidatesState.onRetry} />
          </p>
        ) : (
          <>
            {candidatesState.error && <SveltosRefreshNotice message={candidatesState.error} onRetry={candidatesState.onRetry} />}
            {coverageNotice && (
              <p role="status" className="text-xs text-theme-text-secondary">
                {coverageNotice}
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
                  onChange={event => setSelectedCandidate(options.find(item => item.key === event.target.value))}
                  className="max-w-full rounded-md border border-theme-border bg-theme-base px-2.5 py-1.5 text-xs text-theme-text-primary"
                >
                  <option value="">Choose a cluster</option>
                  {options.map(ref => (
                    <option key={ref.key} value={ref.key}>
                      {sveltosTargetLabel(ref, host.resolveTargetMeta?.(ref)?.displayName)}
                    </option>
                  ))}
                </select>
                {isFiltering && (
                  <span className="text-xs text-theme-text-secondary">Filtering…</span>
                )}
                {explainedTarget?.uid && isSveltosClusterTarget(explainedTarget) && (
                  <SveltosHostLinkElement link={host.resolveDetailLink({
                    kind: explainedTarget.kind,
                    group: explainedTarget.group,
                    namespace: explainedTarget.namespace,
                    name: explainedTarget.name,
                  })} className="text-xs text-accent-text hover:underline">
                    Registration details
                  </SveltosHostLinkElement>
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
              (explainState.loading && !explainState.explanation ? (
                <PaneLoader label="Checking targeting evidence…" />
              ) : explainState.error && !explainState.explanation ? (
                <p role="status" className="text-xs text-theme-text-secondary">
                  {explainState.error}{' '}<SveltosRetryButton onRetry={explainState.onRetry} />
                </p>
              ) : (
                explainState.explanation && (
                  <>
                    {explainState.error && <SveltosRefreshNotice message={explainState.error} onRetry={explainState.onRetry} />}
                    <SveltosTargetingEvidence explanation={explainState.explanation} />
                  </>
                )
              ))}
          </>
        )}
      </section>
    </Collapse>
  )
}
