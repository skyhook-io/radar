import { Fragment, useMemo, useState } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router-dom'
import { AlertTriangle, ExternalLink, FileCode2, FileText, HelpCircle, Server, SlidersHorizontal } from 'lucide-react'
import { clsx } from 'clsx'
import yaml from 'yaml'
import {
  Badge,
  GitOpsDetailFact,
  GitOpsDetailHeader,
  GitOpsDetailTabBar,
  ManagedByChip,
  PaneLoader,
  SVELTOS_CONFIG_GROUP,
  SVELTOS_STATE_LABEL,
  SVELTOS_STATE_TONE,
  StatusDot,
  SveltosPlanOverview,
  SveltosProfileConfigView,
  SveltosTargetBadge,
  SveltosTargetEvidence,
  SveltosTargetList,
  SveltosTargetingEvidence,
  TimeValue,
  formatSveltosCompactTargets,
  formatSveltosDeploysSummary,
  gitOpsRouteForKind,
  gitOpsRouteForOwner,
  sveltosSyncModeLabel,
  isSveltosClusterTarget,
  isSveltosPlanSameAcrossClusters,
  kindToPluralWithGroup,
  radarUpgradeNoteText,
  sveltosClusterKey,
  sveltosPauseLabel,
  sveltosTargetApiKey,
  sveltosTargetParam,
  type GitOpsDetailTabItem,
  type RadarUpgradeRequirement,
  type SelectedResource,
  type SveltosAppliedResource,
  type SveltosClusterRef,
  type SveltosProfileDetail as SveltosProfileDetailData,
  type SveltosTargetDetail,
  type SveltosTargetState,
  sveltosRolloutWaitingSentence,
} from '@skyhook-io/k8s-ui'
import { SveltosTargetLink } from '@skyhook-io/k8s-ui/components/resources/renderers/SveltosRenderers'
import { Collapse, CollapseChevron, useDisclosure } from '@skyhook-io/k8s-ui/components/ui/Collapse'
import { AlertBanner } from '@skyhook-io/k8s-ui/components/ui/drawer-components'
import type { ResourceRef } from '@skyhook-io/k8s-ui/types/core'
import { SEVERITY_TEXT } from '@skyhook-io/k8s-ui/utils/badge-colors'
import { uniqueGitOpsPermissions } from '@skyhook-io/k8s-ui/utils/gitops-permissions'
import { pluralize } from '@skyhook-io/k8s-ui/utils/pluralize'
import { gapReasonText } from '@skyhook-io/k8s-ui/utils/read-actions'
import { resourceCoverageNotice, resourceNarrowedNotice } from '@skyhook-io/k8s-ui/utils/resource-coverage'
import { isListTooLargeError, useGitOpsActionCapabilities, useRadarFeature, useResource } from '../../api/client'
import { isRadarFeatureUnsupported, RadarFeatureUnsupportedError } from '../../api/radarFeatures'
import {
  useSveltosPlanOverview,
  useSveltosProfileDetail,
  useSveltosProfileExplain,
  useSveltosProfileExplainCandidates,
  useSveltosTargetEvidence,
} from '../../api/sveltos'
import { CodeViewer } from '../ui/CodeViewer'
import { SveltosProfilePause } from './SveltosProfilePause'
import { sveltosClusterLocation } from './gitops-navigation'
import { withCrossViewParams } from '../../utils/navigation'

type ProfileTab = 'Clusters' | 'Plan' | 'Config' | 'YAML'

const DEFAULT_LIMIT = 50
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

function formatEvidenceUnsupported(
  support: string,
  error: unknown,
  upgrade: RadarUpgradeRequirement | null | undefined,
  fallback: string,
): string | undefined {
  if (support !== 'unsupported' && !isRadarFeatureUnsupported(error)) return undefined
  const req = error instanceof RadarFeatureUnsupportedError ? error.radarUpgrade : upgrade
  return req ? radarUpgradeNoteText(req) : fallback
}

function SveltosProfilePlanOverview({
  overviewQuery,
  onSelectTarget,
}: {
  overviewQuery: ReturnType<typeof useSveltosPlanOverview>
  onSelectTarget?: (ref: SveltosClusterRef) => void
}) {
  if (overviewQuery.support === 'unknown') return null
  const unsupportedNote = formatEvidenceUnsupported(
    overviewQuery.support,
    overviewQuery.error,
    overviewQuery.upgrade,
    'this cluster runs a Radar that predates dry-run plans.',
  )
  return (
    <SveltosPlanOverview
      groups={overviewQuery.data?.planOverview}
      omittedGroups={overviewQuery.data?.planOverviewOmittedGroups}
      unavailableCount={overviewQuery.data?.planUnavailableCount}
      loading={overviewQuery.isLoading}
      error={unsupportedNote ? undefined : overviewQuery.error?.message}
      unsupportedNote={unsupportedNote}
      truncated={overviewQuery.data?.evidenceTruncated}
      onSelectTarget={onSelectTarget}
    />
  )
}

function SveltosProfileTargetEvidence({
  kind,
  namespace,
  name,
  namespaces,
  dryRun,
  target,
  onOpenResource,
}: {
  kind: string
  namespace: string
  name: string
  namespaces: string[]
  dryRun: boolean
  target: SveltosTargetDetail
  onOpenResource: (resource: SelectedResource) => void
}) {
  const alreadyLoaded = target.applied !== undefined || target.plan !== undefined
  const evidenceQuery = useSveltosTargetEvidence(kind, namespace, name, sveltosTargetParam(target.ref), {
    enabled: !alreadyLoaded,
    namespaces,
  })
  const unsupportedNote = alreadyLoaded
    ? undefined
    : formatEvidenceUnsupported(
        evidenceQuery.support,
        evidenceQuery.error,
        evidenceQuery.upgrade,
        dryRun
          ? 'this cluster runs a Radar that predates dry-run plans.'
          : 'this cluster runs a Radar that predates applied-object details.',
      )
  const resolved = evidenceQuery.target ?? target
  const renderAppliedResource = (resource: SveltosAppliedResource) => {
    if (resource.deploymentType !== 'Local') return undefined
    const label = [resource.namespace, resource.name].filter(Boolean).join('/')
    return (
      <button
        type="button"
        onClick={() => onOpenResource({
          kind: kindToPluralWithGroup(resource.kind, resource.group ?? ''),
          namespace: resource.namespace ?? '',
          name: resource.name,
          group: resource.group,
        })}
        className="text-accent-text hover:underline"
      >
        {label}
      </button>
    )
  }

  return (
    <SveltosTargetEvidence
      target={target.ref}
      dryRun={dryRun}
      rolloutPosition={resolved.rolloutPosition}
      applied={resolved.applied}
      plan={resolved.plan}
      loading={!alreadyLoaded && evidenceQuery.isLoading}
      error={unsupportedNote ? undefined : evidenceQuery.error?.message}
      unsupportedNote={unsupportedNote}
      renderAppliedResource={renderAppliedResource}
    />
  )
}

function ProfileGlanceStrip({
  detail,
  stateFilter,
  onSelectStateFilter,
}: {
  detail: SveltosProfileDetailData
  stateFilter: SveltosTargetState | undefined
  onSelectStateFilter: (next: SveltosTargetState | undefined) => void
}) {
  const { delivery } = detail
  const isDryRun = detail.syncMode === 'DryRun'
  const stateCounts = detail.stateCounts ?? { total: delivery.counts.total }
  const total = delivery.counts.total
  const unreadCount = delivery.counts.unread ?? 0
  const isPartial = delivery.coverageStatus === 'partial'
  const isLowerBound = delivery.certainty === 'lowerBound'
  const boundCount = (n: number) => (isLowerBound && n < total ? `≥${n}` : String(n))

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
      {/* Tile 1: Delivery */}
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
            : pluralize(total, 'matching cluster')}
        </div>
      </div>

      {/* Tile 2: Needs attention */}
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
              {isLowerBound && attentionTotal < total ? '≥' : ''}{pluralize(attentionTotal, 'cluster')}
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
            {unreadCount > 0 && (
              <div className="mt-1 text-[11px] text-theme-text-tertiary">
                {pluralize(unreadCount, 'target')} unreadable
              </div>
            )}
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

      {/* Tile 3: Rollout & mode */}
      <div className="min-w-0 rounded-xl border border-theme-border bg-theme-surface px-4 py-3 shadow-theme-sm">
        <div className="flex h-6 items-center justify-between gap-2">
          <span className="text-[11px] font-medium uppercase tracking-wide text-theme-text-tertiary">
            Rollout &amp; mode
          </span>
        </div>
        <div className="mt-1.5 truncate text-sm font-semibold text-theme-text-primary">
          {(sveltosSyncModeLabel(detail.syncMode) ?? 'Unknown')}
        </div>
        <div className="mt-1 truncate text-[11px] text-theme-text-tertiary" title={rolloutMeta || detail.modeNote?.text}>
          {rolloutMeta || detail.modeNote?.text || 'Default rollout settings'}
        </div>
      </div>
    </div>
  )
}

export function SveltosProfileDetail({
  kind,
  namespace,
  name,
  namespaces,
  onOpenResource,
}: {
  kind: string
  namespace: string
  name: string
  namespaces: string[]
  onOpenResource: (resource: SelectedResource) => void
}) {
  const navigate = useNavigate()
  const [searchParams, setSearchParams] = useSearchParams()
  const selectedTarget = searchParams.get('target') ?? undefined
  const [userTab, setUserTab] = useState<ProfileTab | null>(null)
  const [specYamlOpen, setSpecYamlOpen] = useState(false)
  const [explainOpen, setExplainOpen] = useState(false)
  const [explainPreselect, setExplainPreselect] = useState<{ apiKey: string; label: string } | null>(null)
  const [query, setQuery] = useState('')
  const [stateFilter, setStateFilter] = useState<SveltosTargetState | undefined>()
  const [limit, setLimit] = useState(DEFAULT_LIMIT)

  const expectedKind = kind === 'clusterprofiles' ? 'ClusterProfile' : 'Profile'
  const { support: sveltosSupport } = useRadarFeature('sveltos')

  const detailQuery = useSveltosProfileDetail(kind, namespace, name, {
    namespaces,
    target: selectedTarget,
    limit,
    q: query,
    state: stateFilter,
  })
  const pages = detailQuery.data?.pages
  const firstPage = pages?.[0]
  const detail = pages?.[pages.length - 1]
  const isDryRun = detail?.syncMode === 'DryRun'
  const {
    permissions: actionPermissions,
    disabledReasons: actionDisabledReasons,
    permissionCheckUnavailable,
  } = useGitOpsActionCapabilities(
    kind,
    SVELTOS_CONFIG_GROUP,
    namespace,
    name,
    sveltosSupport === 'supported' && Boolean(detail),
  )
  const [permissionsOpen, setPermissionsOpen] = useState(false)
  const permissionsDisclosure = useDisclosure(permissionsOpen)
  const pauseActionKey = detail?.pauseAnnotationPresent ? 'resume' : 'pause'
  const pauseDisabledReason = actionDisabledReasons[pauseActionKey]
  const deniedPermissions = useMemo(
    () => uniqueGitOpsPermissions(
      Object.values(actionPermissions ?? {})
        .filter(permission => !permission.unsupported && permission.allowed === false)
        .flatMap(permission => permission.denied ?? []),
    ),
    [actionPermissions],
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
  const activeTab: ProfileTab = userTab
    ? (userTab === 'Plan' && !isDryRun ? 'Clusters' : userTab)
    : (isDryRun ? 'Plan' : 'Clusters')

  // Raw object YAML is loaded lazily only when the user opens YAML tab or the Raw spec YAML disclosure in Config.
  const rawResource = useResource<Record<string, unknown>>(kind, namespace, name, SVELTOS_CONFIG_GROUP, {
    enabled: (activeTab === 'YAML' || (activeTab === 'Config' && specYamlOpen)) && Boolean(detail),
  })

  const allTargets = useMemo(() => {
    if (!pages?.length) return []
    const seen = new Set<string>()
    const merged: SveltosTargetDetail[] = []
    for (const page of pages) {
      for (const target of page.targets.items) {
        const key = sveltosClusterKey(target.ref)
        if (seen.has(key)) continue
        seen.add(key)
        merged.push(target)
      }
    }
    return merged
  }, [pages])

  const selectedTargetEnvelope = detail?.selectedTarget ?? firstPage?.selectedTarget

  const pinTarget = (ref: SveltosClusterRef, switchToTab?: ProfileTab) => {
    const next = new URLSearchParams(searchParams)
    next.set('target', sveltosTargetParam(ref))
    setSearchParams(next)
    if (switchToTab) setUserTab(switchToTab)
  }

  const handleLoadMore = () => {
    if (detailQuery.isPlaceholderData || detailQuery.isFetchingNextPage || !detailQuery.hasNextPage) return
    void detailQuery.fetchNextPage()
  }

  const handleQueryChange = (nextQ: string) => {
    setQuery(nextQ)
  }

  const handleStateFilterChange = (nextState: SveltosTargetState | undefined) => {
    setStateFilter(nextState)
  }

  const manager = detail?.relationships?.ownership?.manager
  const open = (ref: ResourceRef) =>
    onOpenResource({
      kind: kindToPluralWithGroup(ref.kind, ref.group ?? ''),
      namespace: ref.namespace,
      name: ref.name,
      group: ref.group,
    })

  const openDependency = (dependency: string, target?: SveltosClusterRef) => {
    const route = gitOpsRouteForKind(expectedKind, namespace, dependency, SVELTOS_CONFIG_GROUP)
    if (!route) return
    const dest = target ? `${route}&target=${encodeURIComponent(sveltosTargetParam(target))}` : route
    navigate(withCrossViewParams(dest, searchParams.toString()))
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

  const unsupportedFeature = detailQuery.support === 'unsupported' || isRadarFeatureUnsupported(detailQuery.error)
  const upgradeRequirement = detailQuery.error instanceof RadarFeatureUnsupportedError
    ? detailQuery.error.radarUpgrade
    : detailQuery.upgrade
  const tooLargeError = isListTooLargeError(detailQuery.error)

  const worstState = detail?.delivery.state
  const pauseLabel = detail ? sveltosPauseLabel(detail.pauseState, detail.reconciliationLabel) : undefined
  const unreconciledDrift = detail?.delivery.driftTargets ?? 0
  const rolloutHaltedBy = detail?.delivery.rolloutHaltedBy
  const totalTargetCount = detail?.delivery.counts.total ?? 0
  const cleanupTotal = detail ? (detail.cleanupTotal ?? detail.cleanup.length) : 0
  const title = namespace ? `${namespace}/${name}` : name

  const showingStateBadge = Boolean(worstState && !detail?.targetsNotEvaluated && !detail?.deletionTimestamp)
  const headerBadges = detail ? (
    <>
      {showingStateBadge && worstState && (
        <SveltosTargetBadge state={worstState} />
      )}
      {isDryRun && !(showingStateBadge && worstState === 'dry-run') && (
        <Badge severity="neutral" size="sm">Dry run</Badge>
      )}
      {rolloutHaltedBy && rolloutHaltedBy.length > 0 && (
        <Badge severity="alert" size="sm">Rollout halted</Badge>
      )}
      {unreconciledDrift > 0 && (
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
                  <button
                    type="button"
                    onClick={() => openDependency(dep)}
                    className="text-accent-text hover:underline"
                  >
                    {dep}
                  </button>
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
        {sveltosSupport === 'supported' && (
          <SveltosProfilePause profile={detail} disabledReason={pauseDisabledReason} />
        )}
        <button
          type="button"
          onClick={() => onOpenResource({ kind, group: SVELTOS_CONFIG_GROUP, namespace, name })}
          className="inline-flex shrink-0 items-center gap-1.5 rounded-md border border-theme-border bg-theme-surface px-2.5 py-1.5 text-xs font-medium text-theme-text-secondary transition-colors hover:bg-theme-hover hover:text-theme-text-primary"
        >
          <ExternalLink className="h-3.5 w-3.5" aria-hidden />
          Open resource
        </button>
      </div>
      {sveltosSupport === 'supported' && pauseDisabledReason && deniedPermissions.length > 0 && (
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
      {sveltosSupport === 'supported' && permissionCheckUnavailable && (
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

  const tabItems = useMemo<readonly GitOpsDetailTabItem<ProfileTab>[]>(() => {
    const targetCount = detail && !detail.targetsNotEvaluated ? totalTargetCount : undefined
    const items: GitOpsDetailTabItem<ProfileTab>[] = [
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
  }, [detail, isDryRun, totalTargetCount])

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

  const planOverviewEnabled = Boolean(detail && activeTab === 'Plan' && isDryRun && totalTargetCount > 0)
  const planOverviewQuery = useSveltosPlanOverview(kind, namespace, name, {
    enabled: planOverviewEnabled,
    namespaces,
  })
  const planOverviewPending =
    planOverviewEnabled && (planOverviewQuery.support === 'unknown' || planOverviewQuery.isLoading)
  const planSameAcrossClusters =
    planOverviewEnabled &&
    isSveltosPlanSameAcrossClusters({
      groups: planOverviewQuery.data?.planOverview,
      omittedGroups: planOverviewQuery.data?.planOverviewOmittedGroups,
      unavailableCount: planOverviewQuery.data?.planUnavailableCount,
    })

  const targetListElement = detail ? (
    <SveltosTargetList
      heading={activeTab === 'Plan' ? 'Per-cluster plans' : undefined}
      autoExpandProblems={!planSameAcrossClusters}
      targets={allTargets}
      targetsTotal={detail.targets.total}
      counts={detail.stateCounts}
      cleanup={detailQuery.cleanupItems ?? detail.cleanup}
      cleanupTotal={detail.cleanupTotal}
      cleanupTruncated={detail.cleanupTruncated}
      cleanupHasMore={detailQuery.cleanupHasMore}
      cleanupPageReset={detailQuery.cleanupPageReset}
      onLoadMoreCleanup={detailQuery.loadMoreCleanup}
      loadingMoreCleanup={detailQuery.loadingMoreCleanup}
      removalPreviews={detailQuery.removalPreviewItems ?? detail.removalPreviews}
      removalPreviewsTotal={detail.removalPreviewsTotal}
      removalPreviewsTruncated={detail.removalPreviewsTruncated}
      removalPreviewsHasMore={detailQuery.removalPreviewsHasMore}
      removalPreviewsPageReset={detailQuery.removalPreviewsPageReset}
      onLoadMoreRemovalPreviews={detailQuery.loadMoreRemovalPreviews}
      loadingMoreRemovalPreviews={detailQuery.loadingMoreRemovalPreviews}
      selectedTarget={detailQuery.isPlaceholderData ? undefined : selectedTargetEnvelope}
      targetsNotEvaluated={detail.targetsNotEvaluated}
      paused={detail.paused}
      loading={detailQuery.isLoading || planOverviewPending}
      hasMore={!detailQuery.isPlaceholderData && Boolean(detailQuery.hasNextPage)}
      pageReset={detailQuery.pageReset}
      pageResetPaused={detailQuery.pageResetPaused}
      onReloadPages={detailQuery.reloadPages}
      limit={detail.targets.limit}
      onLoadMore={handleLoadMore}
      loadingMore={detailQuery.isFetchingNextPage}
      query={query}
      onQueryChange={handleQueryChange}
      stateFilter={stateFilter}
      onStateFilterChange={handleStateFilterChange}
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
      renderTarget={ref => isSveltosClusterTarget(ref) ? (
        <Link className="text-accent-text hover:underline" to={sveltosClusterLocation(ref, searchParams)}>
          {ref.namespace}/{ref.name}
        </Link>
      ) : <SveltosTargetLink target={ref} onNavigate={open} />}
      renderTargetSummary={target => target.summaryRef ? (
        <button
          type="button"
          onClick={() => onOpenResource({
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
      ) : null}
      renderTargetEvidence={target => (
        <SveltosProfileTargetEvidence
          kind={kind}
          namespace={namespace}
          name={name}
          namespaces={namespaces}
          dryRun={detail.syncMode === 'DryRun'}
          target={target}
          onOpenResource={onOpenResource}
        />
      )}
      renderCleanupSummary={record => (
        <button
          type="button"
          onClick={() => onOpenResource({
            kind: 'clustersummaries',
            group: SVELTOS_CONFIG_GROUP,
            namespace: record.summaryRef.namespace ?? '',
            name: record.summaryRef.name,
          })}
          className="text-accent-text hover:underline"
        >
          {record.summaryRef.name}
        </button>
      )}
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

  return (
    <div className="flex h-full min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-theme-base">
      <GitOpsDetailHeader
        onNavigateRoot={() => navigate(withCrossViewParams('/gitops', searchParams.toString()))}
        title={title}
        badges={headerBadges}
        toolLabel="Sveltos"
        kindLabel={expectedKind}
        afterChip={manager && (
          <ManagedByChip
            manager={manager}
            onOpen={owner => navigate(withCrossViewParams(gitOpsRouteForOwner(owner), searchParams.toString()))}
          />
        )}
        freshness={detail?.delivery.lastApplied ? <>{isDryRun ? 'Last evaluated' : 'Last applied'} <TimeValue timestamp={detail.delivery.lastApplied} /></> : undefined}
        facts={headerFacts}
        actions={headerActions}
        footer={headerFooter}
      />

      {unsupportedFeature ? (
        <div className="p-5">
          <AlertBanner
            variant="info"
            title="Sveltos profile details need a newer Radar"
            message={upgradeRequirement ? radarUpgradeNoteText(upgradeRequirement) : 'Upgrade Radar on this cluster to view Sveltos delivery details.'}
          />
        </div>
      ) : detailQuery.isLoading && !detail ? (
        <PaneLoader label="Loading profile…" className="flex-1" />
      ) : tooLargeError ? (
        <div className="flex flex-1 flex-col items-center justify-center gap-3 p-6 text-center">
          <AlertTriangle className="h-6 w-6 text-warning-text" aria-hidden />
          <div className="max-w-md space-y-1">
            <h2 className="text-sm font-semibold text-theme-text-primary">Profile detail too large to show</h2>
            <p className="text-xs text-theme-text-secondary">
              {detailQuery.error?.message || 'This profile detail exceeds Radar’s response size limit. Reduce the page size or narrow filters.'}
            </p>
            {namespaces.length > 0 && (
              <p className="text-xs text-theme-text-tertiary">Scope: {namespaces.join(', ')}</p>
            )}
          </div>
          <div className="flex flex-wrap items-center justify-center gap-2">
            {limit > REDUCED_LIMIT && (
              <button
                type="button"
                onClick={() => { setLimit(REDUCED_LIMIT) }}
                className="rounded-md border border-theme-border bg-theme-elevated px-3 py-1.5 text-xs text-theme-text-primary hover:bg-theme-hover"
              >
                Load fewer targets ({REDUCED_LIMIT} per page)
              </button>
            )}
            {(query !== '' || stateFilter !== undefined) && (
              <button
                type="button"
                onClick={() => { setQuery(''); setStateFilter(undefined) }}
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
            message={detailQuery.error?.message}
          />
        </div>
      ) : (
        <>
          {/* Persistent critical banners visible on every tab */}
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
              kind={kind}
              namespace={namespace}
              name={name}
              namespaces={namespaces}
              preselected={explainPreselect}
            />
            <div className="space-y-4">
              {activeTab === 'Plan' && isDryRun && (
                <>
                  {totalTargetCount > 0 ? (
                    <SveltosProfilePlanOverview
                      overviewQuery={planOverviewQuery}
                      onSelectTarget={ref => pinTarget(ref)}
                    />
                  ) : null}
                  {targetListElement}
                </>
              )}

              {activeTab === 'Clusters' && (
                <>
                  <ProfileGlanceStrip
                    detail={detail}
                    stateFilter={stateFilter}
                    onSelectStateFilter={handleStateFilterChange}
                  />
                  {targetListElement}
                </>
              )}

              {activeTab === 'Config' && (
                <SveltosProfileConfigView
                  profile={detail}
                  onOpenResource={open}
                  onOpenDependency={dep => openDependency(dep)}
                  onSpecYamlOpenChange={setSpecYamlOpen}
                  renderSpecYaml={() =>
                    rawResource.isLoading ? (
                      <PaneLoader label="Loading YAML…" className="h-48" />
                    ) : rawResource.error || !rawResource.data ? (
                      <AlertBanner
                        variant="error"
                        title="Could not read the Sveltos profile YAML"
                        message={rawResource.error?.message}
                        className="mb-0"
                      />
                    ) : (
                      <CodeViewer
                        code={yaml.stringify(rawResource.data.spec ?? {}, { lineWidth: 0 })}
                        language="yaml"
                        showLineNumbers
                      />
                    )
                  }
                />
              )}

              {activeTab === 'YAML' && (
                rawResource.isLoading ? (
                  <PaneLoader label="Loading YAML…" className="h-48" />
                ) : rawResource.error || !rawResource.data ? (
                  <AlertBanner
                    variant="error"
                    title="Could not read the Sveltos profile YAML"
                    message={rawResource.error?.message}
                  />
                ) : (
                  <CodeViewer
                    code={yaml.stringify(rawResource.data, { lineWidth: 0 })}
                    language="yaml"
                    showLineNumbers
                  />
                )
              )}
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
  kind,
  namespace,
  name,
  namespaces,
  preselected,
}: {
  open: boolean
  onClose: () => void
  kind: string
  namespace: string
  name: string
  namespaces: string[]
  preselected?: { apiKey: string; label: string } | null
}) {
  const { panelId } = useDisclosure(open)
  const [selectedCandidate, setSelectedCandidate] = useState<{ apiKey: string; label: string } | null>(preselected ?? null)
  const [filter, setFilter] = useState('')
  const [prevPreselect, setPrevPreselect] = useState(preselected)
  if (preselected !== prevPreselect) {
    setPrevPreselect(preselected)
    if (preselected) setSelectedCandidate(preselected)
  }

  const targetingFeature = useRadarFeature('sveltos')
  const candidatesQuery = useSveltosProfileExplainCandidates(
    kind,
    namespace,
    name,
    { q: filter, limit: 50, namespaces },
    { enabled: open },
  )

  const candidates = useMemo(() => {
    if (candidatesQuery.isError) return []
    return (candidatesQuery.data?.explainCandidates ?? [])
      .filter(ref => isSveltosClusterTarget(ref))
      .map(ref => ({
        apiKey: sveltosTargetApiKey(ref),
        label: sveltosTargetParam(ref),
        ref,
      }))
  }, [candidatesQuery.data, candidatesQuery.isError])

  const selectedApiKey = selectedCandidate?.apiKey ?? ''
  const explainQuery = useSveltosProfileExplain(kind, namespace, name, selectedApiKey ? [selectedApiKey] : [], {
    enabled: open && Boolean(selectedApiKey) && targetingFeature.support === 'supported',
  })

  const unsupportedNote = formatEvidenceUnsupported(
    targetingFeature.support,
    candidatesQuery.error ?? explainQuery.error,
    targetingFeature.upgrade,
    'Targeting explanations need a newer Radar.',
  )
  const options = useMemo(() => {
    if (!selectedCandidate) return candidates
    if (candidates.some(item => item.apiKey === selectedCandidate.apiKey)) return candidates
    return [selectedCandidate, ...candidates]
  }, [candidates, selectedCandidate])
  const candidatesTotal = candidatesQuery.data?.explainCandidatesTotal ?? candidates.length
  const candidatesTruncated = Boolean(candidatesQuery.data?.explainCandidatesTruncated) || candidatesTotal > candidates.length
  const showFilter = candidatesTruncated || candidatesTotal > 50 || filter !== ''
  const isFiltering = candidatesQuery.isFetching && candidatesQuery.isPlaceholderData
  const regCoverage = candidatesQuery.data?.coverage?.sveltosclusters
  const capiCoverage = candidatesQuery.data?.coverage?.clusters
  const coverageNotice =
    resourceCoverageNotice(regCoverage, 'cluster registrations') ??
    resourceNarrowedNotice(regCoverage) ??
    resourceCoverageNotice(capiCoverage, 'Cluster API clusters') ??
    resourceNarrowedNotice(capiCoverage)
  const explanation = explainQuery.data?.targeting?.[0]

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
        ) : targetingFeature.support === 'unknown' ? (
          <PaneLoader label="Checking Radar support…" />
        ) : candidatesQuery.isLoading && !candidatesQuery.data ? (
          <PaneLoader label="Loading cluster registrations…" />
        ) : candidatesQuery.isError ? (
          <p role="status" className="text-xs text-theme-text-secondary">
            Radar couldn’t read cluster registrations.
          </p>
        ) : (
          <>
            {coverageNotice && (
              <p role="status" className="text-xs text-theme-text-secondary">
                {coverageNotice}
              </p>
            )}
            {candidates.length === 0 && !filter.trim() && !selectedCandidate && !candidatesQuery.isPlaceholderData ? (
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
              (explainQuery.isLoading ? (
                <PaneLoader label="Checking targeting evidence…" />
              ) : explainQuery.error ? (
                <p role="status" className="text-xs text-theme-text-secondary">
                  {explainQuery.error.message || 'Radar couldn’t explain targeting for this cluster.'}
                </p>
              ) : (
                explanation && <SveltosTargetingEvidence explanation={explanation} />
              ))}
          </>
        )}
      </section>
    </Collapse>
  )
}
