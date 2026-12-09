import { useId, useMemo, useState } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router-dom'
import { AlertTriangle, ExternalLink, FileCode2, HelpCircle, Layers, Package, Tag } from 'lucide-react'
import { clsx } from 'clsx'
import yaml from 'yaml'
import {
  Badge,
  GitOpsDetailFact,
  GitOpsDetailHeader,
  GitOpsDetailTabBar,
  PaneLoader,
  SVELTOS_CONFIG_GROUP,
  SVELTOS_STATE_LABEL,
  SVELTOS_STATE_ORDER,
  SVELTOS_STATE_TONE,
  SveltosAppliedList,
  SveltosClusterConnectionBadges,
  SveltosClusterMode,
  SveltosEmptyAppliedProfilesLine,
  SveltosStateFilter,
  SveltosTargetBadge,
  SveltosTargetDiagnostics,
  SveltosTargetEvidence,
  SveltosTargetingEvidence,
  TimeValue,
  Tooltip,
  firstSveltosReasonLine,
  sveltosActiveCleanupBehaviorLabel,
  gitOpsRouteForKind,
  kindToPluralWithGroup,
  radarUpgradeNoteText,
  sveltosClusterConnectionStatus,
  sveltosClusterType,
  sveltosTargetApiKey,
  sveltosTargetParam,
  sveltosWorstDeliveryState,
  type GitOpsDetailTabItem,
  type ResourceCoverage,
  type SelectedResource,
  type SveltosAppliedResource,
  type SveltosClusterDetail as SveltosClusterDetailData,
  type SveltosClusterProfileTargeting,
  type SveltosClusterRef,
  type SveltosNonTargetingProfile,
  type SveltosRowTargetState,
  type SveltosTargetState,
} from '@skyhook-io/k8s-ui'
import { Collapse, CollapseChevron, disclosurePanelId, useDisclosure } from '@skyhook-io/k8s-ui/components/ui/Collapse'
import { AlertBanner, KeyValueBadgeList } from '@skyhook-io/k8s-ui/components/ui/drawer-components'
import { getSeverityText } from '@skyhook-io/k8s-ui/utils/badge-colors'
import { pluralize } from '@skyhook-io/k8s-ui/utils/pluralize'
import { boundedCountLabel } from '@skyhook-io/k8s-ui/utils/resource-coverage'
import { isListTooLargeError, useResource } from '../../api/client'
import { isRadarFeatureUnsupported, RadarFeatureUnsupportedError } from '../../api/radarFeatures'
import {
  useSveltosClusterApplied,
  useSveltosClusterDetail,
  useSveltosClusterNonTargeting,
  useSveltosProfileExplain,
  useSveltosTargetEvidence,
} from '../../api/sveltos'
import { CodeViewer } from '../ui/CodeViewer'
import { sveltosClustersLocation } from './gitops-navigation'
import { withCrossViewParams } from '../../utils/navigation'

type ClusterTab = 'Profiles' | 'Applied' | 'YAML'

const linkClass = 'text-accent-text hover:underline'
const PROBLEM_STATES = new Set<SveltosRowTargetState>(['failed', 'conflict', 'wouldConflict', 'blocked'])

function profilePath(
  kind: string,
  namespace: string,
  name: string,
  target: SveltosClusterRef,
  currentParams?: URLSearchParams,
) {
  const path = gitOpsRouteForKind(kind, namespace, name, SVELTOS_CONFIG_GROUP)
  if (!path) return undefined
  const dest = `${path}&target=${encodeURIComponent(sveltosTargetParam(target))}`
  return currentParams ? withCrossViewParams(dest, currentParams.toString()) : dest
}

function formatUnevaluatedProfiles(count: number): string {
  return count === 1
    ? "1 paused profile's targets not evaluated"
    : `${count} paused profiles' targets not evaluated`
}

function hasCoverageGap(cov: ResourceCoverage | undefined): boolean {
  if (!cov) return false
  if (cov.status !== 'complete') return true
  if ('gaps' in cov && cov.gaps.length > 0) return true
  if ('narrowedBy' in cov && (cov.narrowedBy?.length ?? 0) > 0) return true
  return false
}

function ClusterGlanceStrip({
  detail,
  deliveryIncomplete,
  profilesBoundText,
  profilesTooltip,
}: {
  detail: SveltosClusterDetailData
  deliveryIncomplete: boolean
  profilesBoundText: string
  profilesTooltip?: string
}) {
  const reg = detail.registration
  const labelCount = Object.keys(reg.labels ?? {}).length
  const unevaluated = reg.unevaluatedProfiles ?? 0
  const conn = sveltosClusterConnectionStatus({
    registered: Boolean(reg.registered),
    ready: reg.ready,
    disconnected: Boolean(reg.disconnected),
    connectionStatus: reg.connectionStatus,
  })
  const deliverySummary = (() => {
    const counts = reg.counts
    const incomplete = deliveryIncomplete
    const profilesPartial = Boolean(reg.profilesPartial)
    if (!counts || counts.total === 0) {
      return {
        worstState: undefined as SveltosTargetState | undefined,
        value: incomplete ? 'Unknown' : '—',
        subtitle: incomplete ? 'Partial coverage' : undefined,
      }
    }
    const worst = sveltosWorstDeliveryState(counts)
    const dryRunTotal = (counts.dryRun ?? 0) + (counts.wouldConflict ?? 0)
    const wouldConflictCount = counts.wouldConflict ?? 0
    const cleanupCount = counts.cleanup ?? 0
    const deliverableTotal = Math.max(0, counts.total - dryRunTotal - cleanupCount)
    const delivered = counts.delivered ?? 0
    const unknownCount = counts.unknown ?? 0
    const prefix = incomplete ? '≥' : ''
    const notCountedParts: string[] = []
    if (dryRunTotal > 0) {
      notCountedParts.push(
        wouldConflictCount > 0
          ? `${prefix}${dryRunTotal} dry run (${prefix}${wouldConflictCount} would conflict)`
          : `${prefix}${dryRunTotal} dry run`,
      )
    }
    if (cleanupCount > 0) notCountedParts.push(`${prefix}${cleanupCount} cleaning up`)
    const subtitleParts: string[] = []
    if (notCountedParts.length > 0) subtitleParts.push(`Not counted: ${notCountedParts.join(' · ')}`)
    if (deliverableTotal === 0) {
      if (dryRunTotal > 0) {
        const onlyNotes = [
          wouldConflictCount > 0 && `${prefix}${wouldConflictCount} would conflict`,
          cleanupCount > 0 && `${prefix}${cleanupCount} cleaning up`,
          incomplete && 'Partial coverage',
        ].filter(Boolean) as string[]
        return {
          worstState: worst?.state,
          value: `${prefix}${dryRunTotal} dry run`,
          subtitle: onlyNotes.length > 0 ? onlyNotes.join(' · ') : 'Nothing applied',
        }
      }
      return {
        worstState: worst?.state,
        value: `${prefix}${cleanupCount} cleaning up`,
        subtitle: incomplete ? 'Partial coverage' : undefined,
      }
    }
    const hasUnread = unknownCount > 0 || incomplete
    const deliveryUnknown = (hasUnread && delivered === 0) || unknownCount === deliverableTotal
    if (unknownCount > 0) {
      subtitleParts.push(`${unknownCount} ${unknownCount === 1 ? 'profile' : 'profiles'} unreadable`)
    } else if (incomplete) {
      subtitleParts.push('Partial coverage')
    }
    let value: string
    if (deliveryUnknown) {
      value = 'Delivery unknown'
    } else if (profilesPartial) {
      value = `≥${delivered} of ≥${deliverableTotal} delivered`
    } else if (hasUnread) {
      value = `${delivered < deliverableTotal ? '≥' : ''}${delivered} of ${deliverableTotal} delivered`
    } else {
      value = `${delivered} of ${deliverableTotal} delivered`
    }
    return {
      worstState: worst?.state,
      value,
      subtitle: subtitleParts.length > 0 ? subtitleParts.join(' · ') : undefined,
    }
  })()

  return (
    <div className="grid grid-cols-2 gap-3 lg:grid-cols-4">
      {/* Tile 1: Connection */}
      <div className="min-w-0 rounded-xl border border-theme-border bg-theme-surface px-4 py-3 shadow-theme-sm">
        <div className="flex h-6 items-center justify-between gap-2">
          <span className="text-[11px] font-medium uppercase tracking-wide text-theme-text-tertiary">
            Connection
          </span>
          {reg.paused && <Badge severity="info" size="sm">Paused</Badge>}
        </div>
        <div className={clsx('mt-1.5 truncate text-sm font-semibold', getSeverityText(conn.severity))} title={conn.label}>
          {conn.label}
        </div>
        <div className="mt-1 truncate text-[11px] text-theme-text-tertiary">
          <SveltosClusterMode registration={reg} />
        </div>
      </div>

      {/* Tile 2: Kubernetes */}
      <div className="min-w-0 rounded-xl border border-theme-border bg-theme-surface px-4 py-3 shadow-theme-sm">
        <div className="flex h-6 items-center justify-between gap-2">
          <span className="text-[11px] font-medium uppercase tracking-wide text-theme-text-tertiary">
            Kubernetes
          </span>
        </div>
        <div className="mt-1.5 truncate font-mono text-sm font-semibold text-theme-text-primary" title={reg.kubernetesVersion}>
          {reg.kubernetesVersion || 'Unknown'}
        </div>
        <div className="mt-1 truncate text-[11px] text-theme-text-tertiary">
          {labelCount > 0 ? pluralize(labelCount, 'cluster label') : 'No labels recorded'}
        </div>
      </div>

      {/* Tile 3: Delivery */}
      <div className="min-w-0 rounded-xl border border-theme-border bg-theme-surface px-4 py-3 shadow-theme-sm">
        <div className="flex h-6 items-center justify-between gap-2">
          <span className="text-[11px] font-medium uppercase tracking-wide text-theme-text-tertiary">
            Delivery
          </span>
        </div>
        <div
          className={clsx(
            'mt-1.5 truncate text-sm font-semibold',
            deliverySummary.value === '—' || deliverySummary.value === 'Unknown'
              ? 'text-theme-text-secondary'
              : 'text-theme-text-primary',
          )}
          title={deliverySummary.value}
        >
          {deliverySummary.value}
        </div>
        {deliverySummary.subtitle && (
          <div className="mt-1 truncate text-[11px] text-theme-text-tertiary" title={deliverySummary.subtitle}>
            {deliverySummary.subtitle}
          </div>
        )}
      </div>

      {/* Tile 4: Profiles */}
      <div className="min-w-0 rounded-xl border border-theme-border bg-theme-surface px-4 py-3 shadow-theme-sm">
        <div className="flex h-6 items-center justify-between gap-2">
          <span className="text-[11px] font-medium uppercase tracking-wide text-theme-text-tertiary">
            Profiles
          </span>
        </div>
        <div className="mt-1.5 text-sm font-semibold text-theme-text-primary">
          <Tooltip content={profilesTooltip} disabled={!profilesTooltip}>
            <span className={profilesTooltip ? 'cursor-help underline decoration-dotted underline-offset-2' : undefined}>
              {profilesBoundText}
            </span>
          </Tooltip>
        </div>
        <div className="mt-1 truncate text-[11px] text-theme-text-tertiary" title={profilesTooltip}>
          {unevaluated > 0
            ? formatUnevaluatedProfiles(unevaluated)
            : reg.profilesPartial
              ? 'Partial profile coverage'
              : 'Targeting this cluster'}
        </div>
      </div>
    </div>
  )
}

export function SveltosClusterDetail({
  target,
  onOpenResource,
}: {
  target: SveltosClusterRef
  onOpenResource?: (resource: SelectedResource) => void
}) {
  const navigate = useNavigate()
  const [searchParams] = useSearchParams()
  const { namespace, name } = target
  const capi = target.kind === 'Cluster'
  const clusterType = sveltosClusterType(target)
  const targetApiKey = sveltosTargetApiKey(target)
  const [tab, setTab] = useState<ClusterTab>('Profiles')
  const [labelsOpen, setLabelsOpen] = useState(false)
  const labelsDisclosure = useDisclosure(labelsOpen)
  const [nonTargetingOpen, setNonTargetingOpen] = useState(false)
  const [profileQuery, setProfileQuery] = useState('')
  const [stateFilter, setStateFilter] = useState<SveltosTargetState | undefined>()
  const [expandedProfiles, setExpandedProfiles] = useState<ReadonlySet<string>>(new Set())
  const targetPanelBase = useId()

  const detailQuery = useSveltosClusterDetail(clusterType, namespace, name)
  const detail = detailQuery.data

  // Applied objects are loaded lazily only when the user opens the Applied tab.
  const appliedQuery = useSveltosClusterApplied(clusterType, namespace, name, {
    enabled: tab === 'Applied' && Boolean(detail),
  })

  // Raw object YAML is loaded lazily only when the user opens the YAML tab.
  const rawResource = useResource<Record<string, unknown>>(
    capi ? 'clusters' : 'sveltosclusters',
    namespace,
    name,
    target.group,
    { enabled: tab === 'YAML' && Boolean(detail) },
  )

  const unread = useMemo(() => {
    if (!detail) return []
    const cov = detail.coverage ?? {}
    return [
      hasCoverageGap(cov.clusterprofiles) && 'ClusterProfiles',
      hasCoverageGap(cov.profiles) && `Profiles in ${namespace}`,
      hasCoverageGap(cov.clustersummaries) && `ClusterSummaries in ${namespace}`,
    ].filter(Boolean) as string[]
  }, [detail, namespace])

  const unsupportedFeature = detailQuery.support === 'unsupported' || isRadarFeatureUnsupported(detailQuery.error)
  const upgradeRequirement = detailQuery.error instanceof RadarFeatureUnsupportedError
    ? detailQuery.error.radarUpgrade
    : detailQuery.upgrade
  const tooLargeError = isListTooLargeError(detailQuery.error)
  const reg = detail?.registration
  const unevaluatedProfiles = reg?.unevaluatedProfiles ?? 0
  const profileCount = reg?.profileCount ?? detail?.profilesTotal ?? 0
  const profilesPartial = Boolean(reg?.profilesPartial)
  const profilesIncomplete = profilesPartial || unevaluatedProfiles > 0
  const profilesBoundText = profilesIncomplete && !profileCount
    ? 'Unknown'
    : boundedCountLabel(profileCount, profilesIncomplete)

  const profilesTooltip = useMemo(() => {
    const reasons: string[] = []
    if (unevaluatedProfiles > 0) reasons.push(`${formatUnevaluatedProfiles(unevaluatedProfiles)}.`)
    if (profilesPartial) reasons.push('Some ClusterProfiles or Profiles could not be read, so the true count may be higher.')
    return reasons.length > 0 ? reasons.join(' ') : undefined
  }, [profilesPartial, unevaluatedProfiles])

  const labelEntries = Object.entries(reg?.labels ?? {})
  const deliveryIncomplete = Boolean(reg?.partial || reg?.profilesPartial || unread.length > 0)
  const worstDelivery = sveltosWorstDeliveryState(reg?.counts)

  const headerBadges = reg ? (
    <>
      <SveltosClusterConnectionBadges registration={reg} />
      {worstDelivery && (
        <Badge severity={SVELTOS_STATE_TONE[worstDelivery.state].badge} size="sm">
          {deliveryIncomplete && worstDelivery.state !== 'unknown' ? '≥' : ''}{worstDelivery.count} {SVELTOS_STATE_LABEL[worstDelivery.state].toLowerCase()}
        </Badge>
      )}
    </>
  ) : undefined

  const hasHeaderFacts = Boolean(reg && (reg.registrationState || labelEntries.length > 0))
  const headerFacts = hasHeaderFacts && reg ? (
    <div className="flex min-w-0 flex-[1_1_28rem] flex-wrap items-center gap-x-3 gap-y-1 text-[11px] text-theme-text-tertiary">
      {reg.registrationState === 'unreadable' && (
        <GitOpsDetailFact label="Registration" value="Not readable" />
      )}
      {reg.registrationState === 'not-registered' && (
        <GitOpsDetailFact label="Registration" value="Not registered" />
      )}
      {reg.registrationState === 'unknown' && (
        <GitOpsDetailFact label="Registration" value="Unknown" />
      )}
      {labelEntries.length > 0 && (
        <button
          type="button"
          {...labelsDisclosure.buttonProps}
          onClick={() => setLabelsOpen(value => !value)}
          className="inline-flex items-center gap-1 text-accent-text hover:underline"
        >
          <Tag className="h-3 w-3" aria-hidden />
          <span>Labels ({labelEntries.length})</span>
          <CollapseChevron open={labelsOpen} className="h-3 w-3" />
        </button>
      )}
    </div>
  ) : undefined

  const headerActions = onOpenResource ? (
    <button
      type="button"
      onClick={() => onOpenResource({
        kind: capi ? 'clusters' : 'sveltosclusters',
        group: target.group,
        namespace,
        name,
      })}
      className="inline-flex shrink-0 items-center gap-1.5 rounded-md border border-theme-border bg-theme-surface px-2.5 py-1.5 text-xs font-medium text-theme-text-secondary transition-colors hover:bg-theme-hover hover:text-theme-text-primary"
    >
      <ExternalLink className="h-3.5 w-3.5" aria-hidden />
      Open resource
    </button>
  ) : undefined

  const headerFooter = reg && (labelEntries.length > 0 || Boolean(detail?.envelopeTruncated?.length)) ? (
    <>
      {labelEntries.length > 0 && (
        <Collapse open={labelsOpen} id={labelsDisclosure.panelId}>
          <div className="mt-2 border-t border-theme-border-subtle pt-2">
            <KeyValueBadgeList items={reg.labels} />
          </div>
        </Collapse>
      )}
      {Boolean(detail?.envelopeTruncated?.length) && (
        <p className="mt-1.5 text-[11px] text-theme-text-tertiary">
          Some cluster metadata lists were shortened to fit the response size limit.
        </p>
      )}
    </>
  ) : undefined

  const tabItems = useMemo<readonly GitOpsDetailTabItem<ClusterTab>[]>(() => [
    { id: 'Profiles', label: 'Profiles', icon: Layers, count: detail ? profilesBoundText : undefined },
    { id: 'Applied', label: 'Applied', icon: Package },
    { id: 'YAML', label: 'YAML', icon: FileCode2 },
  ], [detail, profilesBoundText])

  const profileStateCounts = useMemo(() => {
    const map = new Map<SveltosTargetState, number>()
    for (const p of detail?.profiles ?? []) {
      if (p.state !== 'cleanup') map.set(p.state, (map.get(p.state) ?? 0) + 1)
    }
    return map
  }, [detail?.profiles])

  const chipStates = SVELTOS_STATE_ORDER.filter(state => profileStateCounts.has(state) || state === stateFilter)

  const filteredProfiles = useMemo(() => {
    const list = detail?.profiles ?? []
    const needle = profileQuery.trim().toLowerCase()
    return list.filter(profile => {
      if (stateFilter && profile.state !== stateFilter) return false
      if (!needle) return true
      const fullName = `${profile.namespace ? `${profile.namespace}/` : ''}${profile.name}`
      return fullName.toLowerCase().includes(needle) || profile.kind.toLowerCase().includes(needle)
    })
  }, [detail?.profiles, profileQuery, stateFilter])

  const toggleProfile = (key: string) => {
    setExpandedProfiles(prev => {
      const next = new Set(prev)
      if (next.has(key)) next.delete(key)
      else next.add(key)
      return next
    })
  }

  return (
    <div className="flex h-full min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-theme-base">
      <GitOpsDetailHeader
        onNavigateRoot={() => navigate(withCrossViewParams('/gitops', searchParams.toString()))}
        breadcrumbs={[{
          label: 'Clusters',
          onClick: () => navigate(sveltosClustersLocation(searchParams)),
          title: 'Back to managed clusters',
        }]}
        title={`${namespace}/${name}`}
        badges={headerBadges}
        toolLabel="Sveltos"
        kindLabel={capi ? 'Cluster API' : 'SveltosCluster'}
        freshness={reg?.pullMode && reg.agentLastReportTime ? (
          <>Agent reported <TimeValue timestamp={reg.agentLastReportTime} /></>
        ) : undefined}
        facts={headerFacts}
        actions={headerActions}
        footer={headerFooter}
      />

      {unsupportedFeature ? (
        <div className="p-5">
          <AlertBanner
            variant="info"
            title="Sveltos cluster details need a newer Radar"
            message={upgradeRequirement ? radarUpgradeNoteText(upgradeRequirement) : 'Upgrade Radar on this cluster to view Sveltos managed cluster details.'}
          />
        </div>
      ) : detailQuery.isLoading && !detail ? (
        <PaneLoader label="Loading cluster registration…" className="flex-1" />
      ) : tooLargeError ? (
        <div className="flex flex-1 flex-col items-center justify-center gap-3 p-6 text-center">
          <AlertTriangle className="h-6 w-6 text-warning-text" aria-hidden />
          <div className="max-w-md space-y-1">
            <h2 className="text-sm font-semibold text-theme-text-primary">Cluster detail too large to show</h2>
            <p className="text-xs text-theme-text-secondary">
              {detailQuery.error?.message || 'This cluster detail exceeds Radar’s response size limit.'}
            </p>
          </div>
        </div>
      ) : !detail ? (
        <div className="p-5">
          <AlertBanner
            variant="warning"
            title="Could not read the cluster registration"
            message={detailQuery.error?.message}
          />
        </div>
      ) : (
        <>
          {reg?.reason && (
            <AlertBanner
              variant={reg.disconnected ? 'error' : 'warning'}
              title={reg.disconnected ? 'Sveltos reported a cluster connection problem' : 'Sveltos connection message'}
              message={reg.reason}
              className="shrink-0 rounded-none border-x-0 border-t-0"
            />
          )}
          {reg?.registrationState === 'unreadable' && (
            <AlertBanner
              variant="warning"
              title="Cluster registration not readable"
              message="Cluster registration could not be read; showing targeting profiles from readable sources."
              className="shrink-0 rounded-none border-x-0 border-t-0"
            />
          )}
          {reg?.registrationState === 'not-registered' && (
            <AlertBanner
              variant="info"
              title="Cluster not registered"
              message="No cluster registration object exists; showing targeting profiles from readable sources."
              className="shrink-0 rounded-none border-x-0 border-t-0"
            />
          )}
          {reg?.registrationState === 'unknown' && (
            <AlertBanner
              variant="warning"
              title="Cluster registration unknown"
              message="Cluster registration could not be verified because API discovery was incomplete; showing targeting profiles from readable sources."
              className="shrink-0 rounded-none border-x-0 border-t-0"
            />
          )}
          {unread.length > 0 && (
            <AlertBanner
              variant="warning"
              title="Partial profile coverage"
              message={`Some profiles or delivery states may be missing. Radar couldn't read all ${unread.join(', ')}.`}
              className="shrink-0 rounded-none border-x-0 border-t-0"
            />
          )}

          <GitOpsDetailTabBar
            tabs={tabItems}
            activeTab={tab}
            onTabChange={setTab}
            ariaLabel="Cluster view"
          />

          <div className="min-h-0 min-w-0 flex-1 overflow-auto p-4">
            <div className="space-y-4">
              {tab === 'Profiles' && (
                <>
                  <ClusterGlanceStrip
                    detail={detail}
                    deliveryIncomplete={deliveryIncomplete}
                    profilesBoundText={profilesBoundText}
                    profilesTooltip={profilesTooltip}
                  />

                  {/* Toolbar row: filter targeting profiles + "Not targeting this cluster" trigger */}
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex flex-wrap items-center gap-2">
                      {detail.profiles.length > 0 && (
                        <>
                          <input
                            type="search"
                            value={profileQuery}
                            onChange={event => setProfileQuery(event.target.value)}
                            placeholder={
                              profilesIncomplete || detail.profilesTruncated
                                ? 'Filter targeting profiles…'
                                : `Filter ${pluralize(detail.profiles.length, 'targeting profile')}…`
                            }
                            aria-label="Filter targeting profiles"
                            className="w-56 rounded-md border border-theme-border bg-theme-surface px-2.5 py-1.5 text-xs text-theme-text-primary placeholder:text-theme-text-tertiary"
                          />
                          {chipStates.length > 1 && (
                            <SveltosStateFilter
                              label="Filter targeting profiles by delivery state"
                              items={chipStates.map(state => ({
                                state,
                                label: SVELTOS_STATE_LABEL[state].toLowerCase(),
                                count: profileStateCounts.get(state) ?? 0,
                                tone: SVELTOS_STATE_TONE[state].dot,
                              }))}
                              selected={stateFilter}
                              onSelect={setStateFilter}
                            />
                          )}
                          {(profileQuery || stateFilter) && (
                            <button
                              type="button"
                              onClick={() => { setProfileQuery(''); setStateFilter(undefined) }}
                              className="text-xs text-accent-text hover:underline"
                            >
                              Clear filters
                            </button>
                          )}
                        </>
                      )}
                    </div>
                    <button
                      type="button"
                      aria-expanded={nonTargetingOpen}
                      onClick={() => setNonTargetingOpen(value => !value)}
                      className={clsx(
                        'ml-auto inline-flex items-center gap-1.5 rounded-md border px-2.5 py-1.5 text-xs font-medium transition-colors',
                        nonTargetingOpen
                          ? 'border-accent bg-accent-muted text-theme-text-primary'
                          : 'border-theme-border bg-theme-surface text-theme-text-secondary hover:bg-theme-hover hover:text-theme-text-primary',
                      )}
                    >
                      <HelpCircle className="h-3.5 w-3.5" aria-hidden />
                      Not targeting this cluster
                    </button>
                  </div>

                  <NonTargetingProfilesPanel
                    open={nonTargetingOpen}
                    onClose={() => setNonTargetingOpen(false)}
                    clusterType={clusterType}
                    namespace={namespace}
                    name={name}
                  />

                  {detail.profilesTruncated && (
                    <p role="status" className="text-xs text-theme-text-tertiary">
                      Showing {detail.profiles.length} of {detail.profilesTotal} targeting profiles because the response size limit was reached.
                    </p>
                  )}

                  {detail.profiles.length === 0 ? (
                    <div className="rounded-xl border border-theme-border bg-theme-surface p-5 shadow-theme-sm">
                      <p className="text-sm text-theme-text-secondary">
                        {unevaluatedProfiles > 0
                          ? `${formatUnevaluatedProfiles(unevaluatedProfiles)}.`
                          : detail.registration.profilesPartial
                            ? 'No readable profiles are known to target this cluster.'
                            : 'No profiles target this cluster.'}
                      </p>
                    </div>
                  ) : filteredProfiles.length === 0 ? (
                    <p className="text-xs text-theme-text-tertiary">
                      No targeting profiles match the current filters.{' '}
                      <button
                        type="button"
                        onClick={() => { setProfileQuery(''); setStateFilter(undefined) }}
                        className="text-accent-text hover:underline"
                      >
                        Clear filters
                      </button>
                    </p>
                  ) : (
                    <div className="@container">
                      <ul className="divide-y divide-theme-border rounded-xl border border-theme-border bg-theme-surface shadow-theme-sm @xl:grid @xl:grid-cols-[auto_minmax(0,max-content)_auto_minmax(0,1fr)] @xl:gap-x-3">
                        {filteredProfiles.map(profile => {
                          const key = `${profile.kind}/${profile.namespace}/${profile.name}`
                          const open = expandedProfiles.has(key)
                          const panelId = disclosurePanelId(targetPanelBase, key)
                          return (
                            <ClusterProfileRow
                              key={key}
                              profile={profile}
                              target={target}
                              targetApiKey={targetApiKey}
                              open={open}
                              panelId={panelId}
                              onToggle={() => toggleProfile(key)}
                              onOpenResource={onOpenResource}
                            />
                          )
                        })}
                      </ul>
                    </div>
                  )}
                </>
              )}

              {tab === 'Applied' && (
                <ClusterAppliedTab
                  appliedQuery={appliedQuery}
                  namespace={namespace}
                  target={target}
                  onOpenResource={onOpenResource}
                />
              )}

              {tab === 'YAML' && (
                rawResource.isLoading ? (
                  <PaneLoader label="Loading cluster YAML…" />
                ) : rawResource.data ? (
                  <CodeViewer code={yaml.stringify(rawResource.data, { lineWidth: 0 })} language="yaml" showLineNumbers />
                ) : (
                  <AlertBanner variant="warning" title="Could not read the cluster YAML" message={rawResource.error?.message} />
                )
              )}
            </div>
          </div>
        </>
      )}
    </div>
  )
}

function ClusterProfileRow({
  profile,
  target,
  targetApiKey,
  open,
  panelId,
  onToggle,
  onOpenResource,
}: {
  profile: SveltosClusterProfileTargeting
  target: SveltosClusterRef
  targetApiKey: string
  open: boolean
  panelId: string
  onToggle: () => void
  onOpenResource?: (resource: SelectedResource) => void
}) {
  const [searchParams] = useSearchParams()
  const path = profilePath(profile.kind, profile.namespace, profile.name, target, searchParams)
  const [whyOpen, setWhyOpen] = useState(false)
  const whyDisclosure = useDisclosure(whyOpen)

  return (
    <li className="@xl:col-span-full @xl:grid @xl:grid-cols-subgrid">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1 px-3 py-2.5 text-sm @xl:col-span-full @xl:grid @xl:grid-cols-subgrid @xl:items-center @xl:gap-y-0">
        <button
          type="button"
          aria-expanded={open}
          aria-controls={panelId}
          aria-label={`${open ? 'Hide' : 'Show'} delivery details for ${profile.name}`}
          onClick={onToggle}
          className="shrink-0 rounded p-1 hover:bg-theme-hover"
        >
          <CollapseChevron open={open} className="h-4 w-4" />
        </button>
        <div className="min-w-0 max-w-[18rem]">
          {path ? (
            <Link to={path} title={profile.name} className={clsx(linkClass, 'block truncate')}>
              {profile.name}
            </Link>
          ) : (
            <span title={profile.name} className="block truncate">{profile.name}</span>
          )}
          <div className="truncate text-xs text-theme-text-tertiary">
            {profile.kind}{profile.namespace && ` · ${profile.namespace}`}
          </div>
        </div>
        <span className="flex shrink-0 items-center gap-1.5">
          <SveltosTargetBadge state={profile.state} />
          {profile.hasDrift && !profile.driftReconciled && (
            <Badge severity="warning" size="sm">Drift</Badge>
          )}
        </span>
        {(() => {
          const cleanupNote = sveltosActiveCleanupBehaviorLabel(profile)
          const inlineReason = [cleanupNote, firstSveltosReasonLine(profile.reason)]
            .filter(Boolean)
            .join(' · ')
          if (!inlineReason) return null
          return (
            <p
              title={profile.reason || cleanupNote}
              className="min-w-0 flex-1 basis-44 line-clamp-2 break-words text-xs text-theme-text-secondary"
            >
              {inlineReason}
            </p>
          )
        })()}
      </div>
      <div className="@xl:col-span-full">
        <Collapse open={open} id={panelId} unmountOnExit>
          <div className="space-y-3 px-3 pb-3.5 pl-12">
            <ClusterProfileDeliveryDiagnostics
              profile={profile}
              target={target}
              onOpenResource={onOpenResource}
            />
            <div className="border-t border-theme-border-subtle pt-2">
              <button
                type="button"
                {...whyDisclosure.buttonProps}
                onClick={() => setWhyOpen(value => !value)}
                className="inline-flex items-center gap-1 text-xs font-medium text-accent-text hover:underline"
              >
                <CollapseChevron open={whyOpen} className="h-3.5 w-3.5" />
                <span>Why targeted?</span>
              </button>
              <Collapse open={whyOpen} id={whyDisclosure.panelId} unmountOnExit>
                <div className="mt-2">
                  <RecordedProfileTargeting profile={profile} targetApiKey={targetApiKey} />
                </div>
              </Collapse>
            </div>
          </div>
        </Collapse>
      </div>
    </li>
  )
}

function ClusterProfileDeliveryDiagnostics({
  profile,
  target,
  onOpenResource,
}: {
  profile: SveltosClusterProfileTargeting
  target: SveltosClusterRef
  onOpenResource?: (resource: SelectedResource) => void
}) {
  const navigate = useNavigate()
  const [searchParams] = useSearchParams()
  const kindPlural = profile.kind === 'ClusterProfile' ? 'clusterprofiles' : 'profiles'
  const dryRun = profile.syncMode === 'DryRun'
  const evidenceQuery = useSveltosTargetEvidence(
    kindPlural,
    profile.namespace,
    profile.name,
    sveltosTargetParam(target),
  )
  const resolved = evidenceQuery.target
  const unsupportedNote =
    evidenceQuery.support === 'unsupported' || isRadarFeatureUnsupported(evidenceQuery.error)
      ? (() => {
          const req = evidenceQuery.error instanceof RadarFeatureUnsupportedError
            ? evidenceQuery.error.radarUpgrade
            : evidenceQuery.upgrade
          return req
            ? radarUpgradeNoteText(req)
            : dryRun
              ? 'this cluster runs a Radar that predates dry-run plans.'
              : 'this cluster runs a Radar that predates applied-object details.'
        })()
      : undefined
  const evidenceError = unsupportedNote ? undefined : evidenceQuery.error?.message

  const summaryAction = profile.summaryRef && onOpenResource ? (
    <button
      type="button"
      onClick={() => onOpenResource({
        kind: 'clustersummaries',
        group: SVELTOS_CONFIG_GROUP,
        namespace: profile.summaryRef!.namespace ?? '',
        name: profile.summaryRef!.name,
      })}
      className="inline-flex items-center gap-1 text-accent-text hover:underline"
    >
      <ExternalLink className="h-3 w-3" aria-hidden />
      Open ClusterSummary
    </button>
  ) : undefined

  const renderAppliedResource = onOpenResource
    ? (resource: SveltosAppliedResource) => {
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
            className={linkClass}
          >
            {label}
          </button>
        )
      }
    : undefined

  if (resolved) {
    return (
      <div className="space-y-2.5">
        {resolved.summaryRef ? (
          <SveltosTargetDiagnostics
            facts={{
              paused: resolved.summaryPaused,
              suspensionReason: resolved.summarySuspension,
              clusterPausedReason: resolved.clusterPausedReason,
              modeNote: resolved.modeNote,
              profileFailure: resolved.profileFailure,
              profileFailureIsOptimisticLockConflict: resolved.profileFailureIsOptimisticLockConflict,
              failureMessage: resolved.summaryFailure,
              isOptimisticLockConflict: resolved.summaryFailureIsOptimisticLockConflict,
              dependencies: resolved.dependencies,
              dependencyBlockers: resolved.dependencyBlockers,
              features: resolved.features,
              helmReleases: resolved.helmReleases,
              truncated: resolved.truncated,
            }}
            paused={profile.paused}
            onOpenDependency={dep => {
              const route = profilePath(profile.kind, profile.namespace, dep, target, searchParams)
              if (route) navigate(route)
            }}
            summaryAction={summaryAction}
          />
        ) : (
          <div className="flex flex-col gap-1.5 text-xs">
            {resolved.profileFailure && (
              <AlertBanner variant="error" title="Profile reconciliation failed for this cluster" message={resolved.profileFailure} className="mb-0" />
            )}
            {resolved.reason && resolved.reason !== resolved.profileFailure && (
              <p className="text-theme-text-secondary">{resolved.reason}</p>
            )}
          </div>
        )}
        <SveltosTargetEvidence
          target={target}
          dryRun={dryRun}
          rolloutPosition={resolved.rolloutPosition}
          applied={resolved.applied}
          plan={resolved.plan}
          error={evidenceError}
          unsupportedNote={unsupportedNote}
          renderAppliedResource={renderAppliedResource}
        />
      </div>
    )
  }

  // Immediate delivery summary from ClusterProfileTargeting while detailed evidence loads or when unavailable.
  const isProblem = PROBLEM_STATES.has(profile.state)
  return (
    <div className="flex flex-col gap-2 text-xs">
      {profile.reason && (
        isProblem ? (
          <AlertBanner
            variant="error"
            className="mb-0"
            title={
              <span className="inline-flex flex-wrap items-center gap-2 text-xs font-semibold">
                <span>{profile.name}</span>
                <SveltosTargetBadge state={profile.state} />
              </span>
            }
          >
            <p className="mt-1 whitespace-pre-wrap break-words font-mono text-[11px] text-theme-text-primary">
              {profile.reason}
            </p>
            {profile.lastApplied && (
              <p className="mt-1.5 text-[11px] text-theme-text-tertiary">
                Last reconciled <TimeValue timestamp={profile.lastApplied} />
              </p>
            )}
          </AlertBanner>
        ) : (
          <p className="text-theme-text-secondary">{profile.reason}</p>
        )
      )}
      {profile.rolloutPosition === 'previous' && (
        <p className="text-theme-text-secondary">
          Sveltos still has the previous profile spec for this cluster.
        </p>
      )}
      {profile.hasDrift && (
        <p className="text-theme-text-secondary">
          {profile.driftReconciled ? 'Drift was detected and Sveltos has reapplied the profile since.' : 'Drift detected; not reapplied yet.'}
        </p>
      )}
      {!profile.reason && profile.lastApplied && (
        <p className="text-theme-text-tertiary">
          Last reconciled <TimeValue timestamp={profile.lastApplied} />
        </p>
      )}
      {evidenceQuery.isLoading && (
        <p className="text-theme-text-tertiary">Loading detailed delivery diagnostics…</p>
      )}
      {(unsupportedNote || evidenceError) && (
        <SveltosTargetEvidence
          target={target}
          dryRun={dryRun}
          error={evidenceError}
          unsupportedNote={unsupportedNote}
        />
      )}
      {summaryAction && <div className="pt-0.5">{summaryAction}</div>}
    </div>
  )
}

function ClusterAppliedTab({
  appliedQuery,
  namespace,
  target,
  onOpenResource,
}: {
  appliedQuery: ReturnType<typeof useSveltosClusterApplied>
  namespace: string
  target: SveltosClusterRef
  onOpenResource?: (resource: SelectedResource) => void
}) {
  const [searchParams] = useSearchParams()
  const appliedUnsupported =
    appliedQuery.support === 'unsupported' || isRadarFeatureUnsupported(appliedQuery.error)
  const appliedUpgrade = appliedQuery.error instanceof RadarFeatureUnsupportedError
    ? appliedQuery.error.radarUpgrade
    : appliedQuery.upgrade

  if (appliedUnsupported) {
    return (
      <AlertBanner
        variant="info"
        title="Applied objects need a newer Radar"
        message={appliedUpgrade ? radarUpgradeNoteText(appliedUpgrade) : 'Upgrade Radar on this cluster to view applied Sveltos objects.'}
      />
    )
  }
  if (appliedQuery.support === 'unknown') {
    return null
  }
  if (appliedQuery.isLoading && !appliedQuery.data) {
    return <PaneLoader label="Loading applied objects…" />
  }
  if (appliedQuery.error) {
    return (
      <AlertBanner
        variant="warning"
        title="Radar couldn't read the applied record"
        message={appliedQuery.error.message}
      />
    )
  }

  const appliedData = appliedQuery.data
  const configCoverage = appliedData?.coverage?.clusterconfigurations
  const configGap = hasCoverageGap(configCoverage)
  const groups = appliedData?.applied ?? []
  const renderAppliedResource = onOpenResource
    ? (resource: SveltosAppliedResource) => {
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
            className={linkClass}
          >
            {label}
          </button>
        )
      }
    : undefined

  const populatedGroups: typeof groups = []
  const specialGroups: typeof groups = []
  const emptyGroups: typeof groups = []
  for (const group of groups) {
    const resourceCount = group.resourcesTotal ?? group.resources?.length ?? 0
    const chartCount = group.chartsTotal ?? group.charts?.length ?? 0
    const totalRecorded = resourceCount + chartCount
    const hasItems = (group.resources?.length ?? 0) + (group.charts?.length ?? 0) > 0
    const groupState = group.state ?? 'recorded'
    const cutByBudget = groupState === 'recorded' && !hasItems && (totalRecorded > 0 || Boolean(group.truncated))
    if (hasItems) {
      populatedGroups.push(group)
    } else if (groupState === 'ownerMismatch' || groupState === 'unavailable' || cutByBudget) {
      specialGroups.push(group)
    } else {
      emptyGroups.push(group)
    }
  }
  const cardGroups = [...populatedGroups, ...specialGroups]

  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-theme-text-tertiary">
        <span>Inventory recorded in this cluster’s ClusterConfiguration.</span>
        <span>Recorded by Sveltos</span>
      </div>

      {(configGap || appliedData?.appliedState === 'unavailable') && (
        <AlertBanner
          variant="warning"
          title="Radar couldn't read the applied record"
          message={`Applied objects may be incomplete. Radar couldn't read the ClusterConfiguration in ${namespace}.`}
          className="mb-0"
        />
      )}
      {(appliedData?.appliedOmittedGroups ?? 0) > 0 && (
        <p role="status" className="text-xs text-theme-text-tertiary">
          {appliedData?.appliedOmittedGroups} more {appliedData?.appliedOmittedGroups === 1 ? 'profile' : 'profiles'} applied objects here but didn't fit the response size limit.
        </p>
      )}
      {appliedData?.appliedTruncated && (
        <p role="status" className="text-xs text-theme-text-tertiary">
          Some applied object lists were shortened to fit the response size limit.
        </p>
      )}

      {groups.length === 0 ? (
        <div className="rounded-xl border border-theme-border bg-theme-surface p-5 shadow-theme-sm">
          <p className="text-sm text-theme-text-secondary">
            {configGap || appliedData?.appliedState === 'unavailable'
              ? "Radar couldn't read the applied record for this cluster."
              : 'Sveltos recorded nothing for this cluster.'}
          </p>
        </div>
      ) : (
        <>
          {cardGroups.length > 0 && (
            <ul className="space-y-3">
              {cardGroups.map(group => {
                const path = profilePath(group.kind, group.namespace ?? '', group.name, target, searchParams)
                const profileLabel = group.namespace ? `${group.namespace}/${group.name}` : group.name
                const resourceCount = group.resourcesTotal ?? group.resources?.length ?? 0
                const chartCount = group.chartsTotal ?? group.charts?.length ?? 0
                const totalRecorded = resourceCount + chartCount
                const recordedSummary = [
                  chartCount > 0 && pluralize(chartCount, 'Helm release'),
                  resourceCount > 0 && pluralize(resourceCount, 'object'),
                ].filter(Boolean).join(' · ')
                const hasItems = (group.resources?.length ?? 0) + (group.charts?.length ?? 0) > 0
                const groupState = group.state ?? 'recorded'
                const cutByBudget = groupState === 'recorded' && !hasItems && (totalRecorded > 0 || Boolean(group.truncated))

                return (
                  <li
                    key={`${group.kind}/${group.namespace ?? ''}/${group.name}`}
                    className="space-y-2.5 rounded-xl border border-theme-border bg-theme-surface p-4 shadow-theme-sm"
                  >
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div className="flex flex-wrap items-center gap-2 text-sm font-medium text-theme-text-primary">
                        <Badge kind={group.kind} size="sm">{group.kind}</Badge>
                        {path ? <Link to={path} className={linkClass}>{profileLabel}</Link> : profileLabel}
                      </div>
                      {groupState === 'recorded' && totalRecorded > 0 && (
                        <span className="text-xs text-theme-text-tertiary">
                          {recordedSummary}
                        </span>
                      )}
                      {groupState === 'ownerMismatch' && (
                        <Badge severity="warning" size="sm">Owner mismatch</Badge>
                      )}
                      {groupState === 'unavailable' && (
                        <Badge severity="warning" size="sm">Unreadable</Badge>
                      )}
                    </div>

                    {groupState === 'ownerMismatch' ? (
                      <p className="text-xs text-warning-text">
                        {group.unavailable || 'Owner mismatch: the applied record belongs to a different profile with this name.'}
                      </p>
                    ) : groupState === 'unavailable' ? (
                      <p className="text-xs text-theme-text-secondary">
                        Radar couldn't read the applied record{group.unavailable ? `: ${group.unavailable}` : '.'}
                      </p>
                    ) : cutByBudget ? (
                      <p className="text-xs text-theme-text-tertiary">
                        {totalRecorded > 0
                          ? `${recordedSummary} recorded; not shown here because the response was shortened.`
                          : 'Applied objects were not shown here because the response was shortened.'}
                      </p>
                    ) : (
                      <SveltosAppliedList
                        resources={group.resources}
                        charts={group.charts}
                        target={target}
                        renderAppliedResource={renderAppliedResource}
                      />
                    )}

                    {group.truncated && !cutByBudget && (
                      <p className="text-xs text-theme-text-tertiary">
                        Applied list for this profile was shortened to fit the response size limit.
                      </p>
                    )}
                  </li>
                )
              })}
            </ul>
          )}

          {emptyGroups.length > 0 && (
            <SveltosEmptyAppliedProfilesLine
              key={`${target.kind}/${target.namespace}/${target.name}`}
              profiles={emptyGroups}
              label="Nothing recorded for:"
              renderProfile={group => {
                const path = profilePath(group.kind, group.namespace ?? '', group.name, target, searchParams)
                const profileLabel = group.namespace ? `${group.namespace}/${group.name}` : group.name
                return path ? <Link to={path} className={linkClass}>{profileLabel}</Link> : profileLabel
              }}
            />
          )}
        </>
      )}
    </div>
  )
}

function RecordedProfileTargeting({
  profile,
  targetApiKey,
}: {
  profile: SveltosClusterProfileTargeting
  targetApiKey: string
}) {
  const kindPlural = profile.kind === 'ClusterProfile' ? 'clusterprofiles' : 'profiles'
  const explainQuery = useSveltosProfileExplain(kindPlural, profile.namespace, profile.name, [targetApiKey])
  const unsupported = explainQuery.support === 'unsupported' || isRadarFeatureUnsupported(explainQuery.error)
  const upgrade = explainQuery.error instanceof RadarFeatureUnsupportedError
    ? explainQuery.error.radarUpgrade
    : explainQuery.upgrade

  if (unsupported) {
    return (
      <p role="status" className="text-xs text-theme-text-secondary">
        {upgrade ? radarUpgradeNoteText(upgrade) : 'Targeting explanations need a newer Radar.'}
      </p>
    )
  }
  if (explainQuery.support === 'unknown' || explainQuery.isLoading) {
    return <PaneLoader label="Checking targeting evidence…" />
  }
  if (explainQuery.error) {
    return (
      <p role="status" className="text-xs text-theme-text-secondary">
        {explainQuery.error.message || 'Radar couldn’t explain targeting for this profile.'}
      </p>
    )
  }
  const explanation = explainQuery.data?.targeting?.[0]
  return explanation ? <SveltosTargetingEvidence explanation={explanation} /> : null
}

function NonTargetingProfilesPanel({
  open,
  onClose,
  clusterType,
  namespace,
  name,
}: {
  open: boolean
  onClose: () => void
  clusterType: 'sveltos' | 'capi'
  namespace: string
  name: string
}) {
  const { panelId } = useDisclosure(open)
  const [query, setQuery] = useState('')

  const nonTargetingQuery = useSveltosClusterNonTargeting(
    clusterType,
    namespace,
    name,
    { q: query },
    { enabled: open },
  )

  const pages = nonTargetingQuery.data?.pages
  const lastPage = pages?.[pages.length - 1]
  const items = useMemo(() => {
    if (!pages?.length) return []
    const seen = new Set<string>()
    const merged: SveltosNonTargetingProfile[] = []
    for (const page of pages) {
      for (const item of page.nonTargeting ?? []) {
        const key = `${item.kind}/${item.namespace}/${item.name}`
        if (seen.has(key)) continue
        seen.add(key)
        merged.push(item)
      }
    }
    return merged
  }, [pages])

  const total = lastPage?.nonTargetingTotal ?? items.length
  const pageLimit = lastPage?.limit ?? 50
  const remaining = lastPage?.nextOffset !== undefined
    ? Math.max(1, total - lastPage.nextOffset)
    : Math.max(1, total - items.length)
  const unsupported =
    nonTargetingQuery.support === 'unsupported' || isRadarFeatureUnsupported(nonTargetingQuery.error)
  const upgrade = nonTargetingQuery.error instanceof RadarFeatureUnsupportedError
    ? nonTargetingQuery.error.radarUpgrade
    : nonTargetingQuery.upgrade

  const setGaps = useMemo(() => {
    const cov = lastPage?.coverage ?? {}
    return [
      hasCoverageGap(cov.clustersets) && 'ClusterSets',
      hasCoverageGap(cov.sets) && `Sets in ${namespace}`,
    ].filter(Boolean) as string[]
  }, [lastPage?.coverage, namespace])

  return (
    <Collapse open={open} id={panelId} unmountOnExit>
      <section className="space-y-2.5 rounded-xl border border-theme-border bg-theme-surface p-4 shadow-theme-sm">
        <div className="flex items-center justify-between gap-2">
          <div className="flex items-center gap-1.5 text-sm font-medium text-theme-text-primary">
            <CollapseChevron open={open} className="h-4 w-4 text-theme-text-tertiary" />
            <span>
              Not targeting this cluster
              {lastPage !== undefined && !query.trim() && ` · ${total} readable`}
            </span>
          </div>
          <button
            type="button"
            onClick={onClose}
            className="text-xs text-theme-text-secondary hover:text-theme-text-primary"
          >
            Hide
          </button>
        </div>

        {unsupported ? (
          <p role="status" className="text-xs text-theme-text-secondary">
            {upgrade ? radarUpgradeNoteText(upgrade) : 'Targeting explanations need a newer Radar.'}
          </p>
        ) : nonTargetingQuery.support === 'unknown' ? (
          <PaneLoader label="Checking Radar support…" />
        ) : (
          <>
            <p className="text-xs text-theme-text-secondary">
              Sveltos hasn’t recorded these profiles as targeting this cluster.
            </p>
            {setGaps.length > 0 && (
              <p role="status" className="text-xs text-theme-text-secondary">
                Radar couldn’t read all {setGaps.join(', ')}. Profiles referencing unreadable sets show Can’t tell.
              </p>
            )}
            <input
              type="search"
              value={query}
              onChange={event => setQuery(event.target.value)}
              aria-label="Filter profiles by name or namespace"
              placeholder="Filter non-targeting profiles…"
              className="w-60 rounded-md border border-theme-border bg-theme-base px-2.5 py-1.5 text-xs text-theme-text-primary placeholder:text-theme-text-tertiary"
            />
            {nonTargetingQuery.isLoading && !pages ? (
              <PaneLoader label="Loading non-targeting profiles…" />
            ) : nonTargetingQuery.error && items.length === 0 ? (
              <p role="status" className="text-xs text-theme-text-secondary">
                {nonTargetingQuery.error.message || 'Radar couldn’t load non-targeting profiles.'}
              </p>
            ) : items.length > 0 ? (
              <ul className="divide-y divide-theme-border rounded-lg border border-theme-border bg-theme-base">
                {items.map(item => (
                  <NonTargetingProfileRow
                    key={`${item.kind}/${item.namespace}/${item.name}`}
                    item={item}
                  />
                ))}
              </ul>
            ) : total > 0 ? (
              <p role="status" className="text-xs text-theme-text-secondary">
                {nonTargetingQuery.hasNextPage
                  ? `${total} ${total === 1 ? 'profile doesn’t' : 'profiles don’t'} target this cluster; their details didn’t fit in this response. Load them one page at a time.`
                  : `${total} ${total === 1 ? 'profile doesn’t' : 'profiles don’t'} target this cluster, but ${total === 1 ? 'its details' : 'their details'} didn’t fit in the response budget.`}
              </p>
            ) : (
              <p className="text-xs text-theme-text-secondary">
                {query.trim() ? 'No profiles match the filter.' : 'No readable profiles to explain.'}
              </p>
            )}
            {items.length > 0 && nonTargetingQuery.error && (
              <p role="status" className="text-xs text-theme-text-secondary">
                {nonTargetingQuery.error.message || 'Radar couldn’t load more non-targeting profiles.'}
              </p>
            )}
            {nonTargetingQuery.hasNextPage && (
              <button
                type="button"
                disabled={nonTargetingQuery.isFetchingNextPage}
                onClick={() => void nonTargetingQuery.fetchNextPage()}
                className={`${linkClass} text-xs disabled:opacity-50`}
              >
                {nonTargetingQuery.isFetchingNextPage
                  ? 'Loading more…'
                  : `Show ${Math.min(pageLimit, remaining)} more`}
              </button>
            )}
          </>
        )}
      </section>
    </Collapse>
  )
}

function NonTargetingProfileRow({ item }: { item: SveltosNonTargetingProfile }) {
  const [open, setOpen] = useState(false)
  const { buttonProps, panelId } = useDisclosure(open)
  const { name, namespace, explanation } = item
  const summary = explanation.recorded === 'not-evaluated'
    ? 'Paused · targets not evaluated'
    : explanation.verdict === 'unknown'
      ? `Can’t tell · ${explanation.reason}`
      : explanation.disagreement
        ? `Radar finds a match · ${explanation.reason}`
        : explanation.reason

  return (
    <li>
      <button
        {...buttonProps}
        type="button"
        onClick={() => setOpen(value => !value)}
        aria-label={`${open ? 'Hide' : 'Show'} targeting details for ${namespace ? `${namespace}/` : ''}${name}`}
        className="flex w-full min-w-0 items-center gap-2 px-3 py-2 text-left hover:bg-theme-hover"
      >
        <CollapseChevron open={open} className="h-4 w-4 shrink-0" />
        <span className="min-w-0 max-w-[45%] shrink-0 truncate text-sm text-theme-text-primary">
          {namespace && `${namespace}/`}
          {name}
        </span>
        <span title={summary} className="min-w-0 flex-1 truncate text-xs text-theme-text-secondary">
          {summary}
        </span>
      </button>
      <Collapse open={open} id={panelId} mountLazily>
        <div className="px-3 pb-3 pl-9">
          <SveltosTargetingEvidence explanation={explanation} />
        </div>
      </Collapse>
    </li>
  )
}
