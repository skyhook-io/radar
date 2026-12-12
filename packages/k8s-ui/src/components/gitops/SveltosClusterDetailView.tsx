import type { ReactNode } from 'react'
import { useId, useMemo, useState } from 'react'
import { AlertTriangle, ExternalLink, FileCode2, HelpCircle, Layers, Package, Tag } from 'lucide-react'
import { clsx } from 'clsx'
import yaml from 'yaml'
import { Badge } from '../ui/Badge'
import { CodeViewer } from '../ui/CodeViewer'
import { Collapse, CollapseChevron, disclosurePanelId, useDisclosure } from '../ui/Collapse'
import { AlertBanner, KeyValueBadgeList } from '../ui/drawer-components'
import { PaneLoader } from '../ui/PaneLoader'
import { TimeValue } from '../ui/ScheduleValue'
import { Tooltip } from '../ui/Tooltip'
import type { ResourceCoverage } from '../../types/resource-coverage'
import { getSeverityText } from '../../utils/badge-colors'
import { pluralize } from '../../utils/pluralize'
import { boundedCountLabel } from '../../utils/resource-coverage'
import { GitOpsDetailFact, GitOpsDetailHeader, GitOpsDetailTabBar, type GitOpsDetailTabItem } from './GitOpsDetailHeader'
import { SveltosClusterConnectionBadges, SveltosClusterMode } from './SveltosClusterTable'
import { SveltosStateFilter } from './SveltosStateFilter'
import { SveltosTargetDiagnostics } from './SveltosTargetDiagnostics'
import { SveltosAppliedList, SveltosEmptyAppliedProfilesLine, SveltosTargetEvidence } from './SveltosTargetEvidence'
import { SveltosTargetBadge } from './SveltosTargetList'
import { SveltosTargetingEvidence } from './SveltosTargetingEvidence'
import { WorkloadHealthCell } from './workload-health'
import {
  SVELTOS_CONFIG_GROUP,
  SVELTOS_PROBLEM_STATES,
  SVELTOS_STATE_LABEL,
  SVELTOS_STATE_ORDER,
  SVELTOS_STATE_TONE,
  firstSveltosReasonLine,
  sveltosActiveCleanupBehaviorLabel,
  sveltosClusterConnectionStatus,
  sveltosTargetServerKey,
  sveltosTargetUrlParam,
  type SveltosClusterDetail,
  sveltosProfileOnClusterWorkloadHealth,
  sveltosRegistrationWorkloadHealth,
  type SveltosRef,
  type SveltosClusterProfileRow,
  type SveltosTargetState,
  sveltosPageTruncated,
} from './sveltos-display'
import {
  SveltosHostLinkElement,
  createHostAppliedChartRenderer,
  createHostAppliedResourceRenderer,
  type SveltosClusterDetailHost,
} from './sveltos-host-adapter'

export type SveltosClusterDetailTab = 'Profiles' | 'Applied' | 'YAML'

const linkClass = 'text-accent-text hover:underline'

export interface SveltosClusterDetailViewProps {
  target: SveltosRef
  detail?: SveltosClusterDetail
  loading?: boolean
  error?: string
  unsupportedNote?: ReactNode
  tooLarge?: boolean
  tooLargeMessage?: string
  host: SveltosClusterDetailHost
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

function profileRouteTarget(
  kind: string,
  namespace: string,
  name: string,
  target: SveltosRef,
) {
  return {
    kind,
    group: SVELTOS_CONFIG_GROUP,
    namespace,
    name,
    target: sveltosTargetUrlParam(target),
  }
}

function ClusterGlanceStrip({
  detail,
  deliveryIncomplete,
  profilesBoundText,
  profilesTooltip,
  host,
}: {
  detail: SveltosClusterDetail
  deliveryIncomplete: boolean
  profilesBoundText: string
  profilesTooltip?: string
  host: SveltosClusterDetailHost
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
  const delivery = reg.delivery
  const deliveryValue = delivery
    ? (delivery.breakdown || delivery.badgeLabel)
    : (deliveryIncomplete ? 'Unknown' : '—')
  const deliverySubtitle = delivery
    ? (delivery.certainty !== 'exact'
        ? 'Partial coverage'
        : undefined)
    : (deliveryIncomplete ? 'Partial coverage' : undefined)
  const workloadHealth = sveltosRegistrationWorkloadHealth(reg)

  return (
    <div className={clsx('grid grid-cols-2 gap-3', workloadHealth ? 'lg:grid-cols-5' : 'lg:grid-cols-4')}>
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

      <div className="min-w-0 rounded-xl border border-theme-border bg-theme-surface px-4 py-3 shadow-theme-sm">
        <div className="flex h-6 items-center justify-between gap-2">
          <span className="text-[11px] font-medium uppercase tracking-wide text-theme-text-tertiary">
            Delivery
          </span>
          {delivery?.badgeLabel && delivery.badgeLabel !== deliveryValue && (
            <Badge severity={delivery.badgeSeverity} size="sm">{delivery.badgeLabel}</Badge>
          )}
        </div>
        <div
          className={clsx(
            'mt-1.5 truncate text-sm font-semibold',
            deliveryValue === '—' || deliveryValue === 'Unknown'
              ? 'text-theme-text-secondary'
              : 'text-theme-text-primary',
          )}
          title={deliveryValue}
        >
          {deliveryValue}
        </div>
        {deliverySubtitle && (
          <div className="mt-1 truncate text-[11px] text-theme-text-tertiary" title={deliverySubtitle}>
            {deliverySubtitle}
          </div>
        )}
      </div>

      {workloadHealth && (
        <div className="min-w-0 rounded-xl border border-theme-border bg-theme-surface px-4 py-3 shadow-theme-sm">
          <div className="flex h-6 items-center justify-between gap-2">
            <span className="text-[11px] font-medium uppercase tracking-wide text-theme-text-tertiary">
              Workload health
            </span>
          </div>
          <div className="mt-1.5">
            <WorkloadHealthCell
              health={workloadHealth}
              onLinkClick={
                host.onOpenWorkloadHealth && workloadHealth.href
                  ? event => host.onOpenWorkloadHealth!(workloadHealth.href!, event)
                  : undefined
              }
            />
          </div>
        </div>
      )}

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

export function SveltosClusterDetailView({
  target,
  detail,
  loading = false,
  error,
  unsupportedNote,
  tooLarge = false,
  tooLargeMessage,
  host,
}: SveltosClusterDetailViewProps) {
  const { namespace = '', name } = target
  const capi = target.kind === 'Cluster'
  const targetApiKey = sveltosTargetServerKey(target)
  const [tab, setTab] = useState<SveltosClusterDetailTab>('Profiles')
  const [labelsOpen, setLabelsOpen] = useState(false)
  const labelsDisclosure = useDisclosure(labelsOpen)
  const [nonTargetingOpen, setNonTargetingOpen] = useState(false)
  const [profileQuery, setProfileQuery] = useState('')
  const [stateFilter, setStateFilter] = useState<SveltosTargetState | undefined>()
  const [expandedProfiles, setExpandedProfiles] = useState<ReadonlySet<string>>(new Set())
  const targetPanelBase = useId()

  const appliedState = host.useClusterApplied(tab === 'Applied' && Boolean(detail))
  const rawYaml = host.loadRawYaml(tab === 'YAML' && Boolean(detail))

  const unread = useMemo(() => {
    if (!detail) return []
    const cov = detail.coverage ?? {}
    return [
      hasCoverageGap(cov.clusterprofiles) && 'ClusterProfiles',
      hasCoverageGap(cov.profiles) && `Profiles in ${namespace}`,
      hasCoverageGap(cov.clustersummaries) && `ClusterSummaries in ${namespace}`,
    ].filter(Boolean) as string[]
  }, [detail, namespace])

  const reg = detail?.registration
  const unevaluatedProfiles = reg?.unevaluatedProfiles ?? 0
  const profileCount = reg?.profileCount ?? detail?.profiles.total ?? 0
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

  const headerBadges = reg ? (
    <>
      <SveltosClusterConnectionBadges registration={reg} />
      {reg.delivery?.badgeLabel && (
        <Badge severity={reg.delivery.badgeSeverity} size="sm">
          {reg.delivery.badgeLabel}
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
      {reg.registrationState === 'notRegistered' && (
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

  const headerActions = host.onOpenResource ? (
    <button
      type="button"
      onClick={() => host.onOpenResource!({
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

  const tabItems = useMemo<readonly GitOpsDetailTabItem<SveltosClusterDetailTab>[]>(() => [
    { id: 'Profiles', label: 'Profiles', icon: Layers, count: detail ? profilesBoundText : undefined },
    { id: 'Applied', label: 'Applied', icon: Package },
    { id: 'YAML', label: 'YAML', icon: FileCode2 },
  ], [detail, profilesBoundText])

  const profileStateCounts = useMemo(() => {
    const map = new Map<SveltosTargetState, number>()
    for (const p of detail?.profiles.items ?? []) {
      const state = p.delivery?.state
      if (state && state !== 'cleanup') map.set(state, (map.get(state) ?? 0) + 1)
    }
    return map
  }, [detail?.profiles.items])

  const chipStates = SVELTOS_STATE_ORDER.filter(state => profileStateCounts.has(state) || state === stateFilter)

  const filteredProfiles = useMemo(() => {
    const list = detail?.profiles.items ?? []
    const needle = profileQuery.trim().toLowerCase()
    return list.filter(profile => {
      if (stateFilter && profile.delivery?.state !== stateFilter) return false
      if (!needle) return true
      const fullName = `${profile.profile.namespace ? `${profile.profile.namespace}/` : ''}${profile.profile.name}`
      return fullName.toLowerCase().includes(needle) || profile.profile.kind.toLowerCase().includes(needle)
    })
  }, [detail?.profiles.items, profileQuery, stateFilter])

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
        onNavigateRoot={() => {
          if (host.onNavigateBack) host.onNavigateBack()
          else window.location.assign(host.backHref)
        }}
        breadcrumbs={[{
          label: 'Clusters',
          onClick: () => {
            if (host.onNavigateClustersBack) host.onNavigateClustersBack()
            else if (host.clustersBackHref) window.location.assign(host.clustersBackHref)
            else if (host.onNavigateBack) host.onNavigateBack()
            else window.location.assign(host.backHref)
          },
          title: 'Back to managed clusters',
        }]}
        title={`${namespace}/${name}`}
        badges={headerBadges}
        toolLabel="Sveltos"
        kindLabel={capi ? 'Cluster API' : 'SveltosCluster'}
        afterChip={host.contextChip}
        freshness={reg?.pullMode && reg.agentLastReportTime ? (
          <>Agent reported <TimeValue timestamp={reg.agentLastReportTime} /></>
        ) : undefined}
        facts={headerFacts}
        actions={headerActions}
        footer={headerFooter}
      />

      {unsupportedNote ? (
        <div className="p-5">
          <AlertBanner
            variant="info"
            title="Sveltos cluster details need a newer Radar"
            message={unsupportedNote}
          />
        </div>
      ) : loading && !detail ? (
        <PaneLoader label="Loading cluster registration…" className="flex-1" />
      ) : tooLarge ? (
        <div className="flex flex-1 flex-col items-center justify-center gap-3 p-6 text-center">
          <AlertTriangle className="h-6 w-6 text-warning-text" aria-hidden />
          <div className="max-w-md space-y-1">
            <h2 className="text-sm font-semibold text-theme-text-primary">Cluster detail too large to show</h2>
            <p className="text-xs text-theme-text-secondary">
              {tooLargeMessage || 'This cluster detail exceeds Radar’s response size limit.'}
            </p>
          </div>
        </div>
      ) : !detail ? (
        <div className="p-5">
          <AlertBanner
            variant="warning"
            title="Could not read the cluster registration"
            message={error}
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
          {reg?.registrationState === 'notRegistered' && (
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
                    host={host}
                  />

                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex flex-wrap items-center gap-2">
                      {detail.profiles.items.length > 0 && (
                        <>
                          <input
                            type="search"
                            value={profileQuery}
                            onChange={event => setProfileQuery(event.target.value)}
                            placeholder={
                              profilesIncomplete || sveltosPageTruncated(detail.profiles)
                                ? 'Filter targeting profiles…'
                                : `Filter ${pluralize(detail.profiles.items.length, 'targeting profile')}…`
                            }
                            aria-label="Filter targeting profiles"
                            className="w-56 rounded-md border border-theme-border bg-theme-surface px-2.5 py-1.5 text-xs text-theme-text-primary placeholder:text-theme-text-tertiary"
                          />
                          {chipStates.length > 1 && (
                            <div className="flex flex-wrap items-center gap-1.5">
                              {sveltosPageTruncated(detail.profiles) && (
                                <span className="text-[11px] text-theme-text-tertiary">Shown rows:</span>
                              )}
                              <SveltosStateFilter
                                label={
                                  sveltosPageTruncated(detail.profiles)
                                    ? 'Filter shown targeting profiles by delivery state'
                                    : 'Filter targeting profiles by delivery state'
                                }
                                items={chipStates.map(state => {
                                  const rawCount = profileStateCounts.get(state) ?? 0
                                  return {
                                    state,
                                    label: SVELTOS_STATE_LABEL[state].toLowerCase(),
                                    count: !sveltosPageTruncated(detail.profiles) && profilesIncomplete
                                      ? boundedCountLabel(rawCount, true)
                                      : rawCount,
                                    tone: SVELTOS_STATE_TONE[state].dot,
                                  }
                                })}
                                selected={stateFilter}
                                onSelect={setStateFilter}
                              />
                            </div>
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
                    host={host}
                  />

                  {sveltosPageTruncated(detail.profiles) && (
                    <p role="status" className="text-xs text-theme-text-tertiary">
                      Showing {detail.profiles.items.length} of {boundedCountLabel(detail.profiles.total, profilesIncomplete)} targeting profiles because the response size limit was reached.
                    </p>
                  )}

                  {detail.profiles.items.length === 0 ? (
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
                    (() => {
                      const showProfileWorkloadHealth = detail.profiles.items.some(profile => sveltosProfileOnClusterWorkloadHealth(profile) != null)
                      return (
                        <div className="@container">
                          <ul
                            className={clsx(
                              'divide-y divide-theme-border rounded-xl border border-theme-border bg-theme-surface shadow-theme-sm @xl:grid @xl:gap-x-3',
                              showProfileWorkloadHealth
                                ? '@xl:grid-cols-[auto_minmax(0,max-content)_auto_auto_minmax(0,1fr)]'
                                : '@xl:grid-cols-[auto_minmax(0,max-content)_auto_minmax(0,1fr)]',
                            )}
                          >
                            {filteredProfiles.map(profile => {
                              const key = `${profile.profile.kind}/${profile.profile.namespace}/${profile.profile.name}`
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
                                  showWorkloadHealth={showProfileWorkloadHealth}
                                  host={host}
                                />
                              )
                            })}
                          </ul>
                        </div>
                      )
                    })()
                  )}
                </>
              )}

              {tab === 'Applied' && (
                <ClusterAppliedTab
                  appliedState={appliedState}
                  namespace={namespace}
                  target={target}
                  host={host}
                />
              )}

              {tab === 'YAML' && (
                rawYaml.loading ? (
                  <PaneLoader label="Loading cluster YAML…" />
                ) : rawYaml.data ? (
                  <div className={host.sensitiveClassName}>
                    <CodeViewer
                      code={yaml.stringify(rawYaml.data, { lineWidth: 0 })}
                      language="yaml"
                      theme={host.codeTheme}
                      showLineNumbers
                    />
                  </div>
                ) : (
                  <AlertBanner variant="warning" title="Could not read the cluster YAML" message={rawYaml.error} />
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
  showWorkloadHealth,
  host,
}: {
  profile: SveltosClusterProfileRow
  target: SveltosRef
  targetApiKey: string
  open: boolean
  panelId: string
  onToggle: () => void
  showWorkloadHealth: boolean
  host: SveltosClusterDetailHost
}) {
  const profileLink = host.resolveDetailLink?.(profileRouteTarget(profile.profile.kind, profile.profile.namespace ?? '', profile.profile.name, target))
  const [whyOpen, setWhyOpen] = useState(false)
  const whyDisclosure = useDisclosure(whyOpen)

  const workloadHealth = sveltosProfileOnClusterWorkloadHealth(profile)
  return (
    <li className="@xl:col-span-full @xl:grid @xl:grid-cols-subgrid">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1 px-3 py-2.5 text-sm @xl:col-span-full @xl:grid @xl:grid-cols-subgrid @xl:items-center @xl:gap-y-0">
        <button
          type="button"
          aria-expanded={open}
          aria-controls={panelId}
          aria-label={`${open ? 'Hide' : 'Show'} delivery details for ${profile.profile.name}`}
          onClick={onToggle}
          className="shrink-0 rounded p-1 hover:bg-theme-hover"
        >
          <CollapseChevron open={open} className="h-4 w-4" />
        </button>
        <div className="min-w-0 max-w-[18rem]">
          <SveltosHostLinkElement
            link={profileLink}
            title={profile.profile.name}
            className={clsx(linkClass, 'block truncate')}
          >
            {profile.profile.name}
          </SveltosHostLinkElement>
          <div className="truncate text-xs text-theme-text-tertiary">
            {profile.profile.kind}{profile.profile.namespace && ` · ${profile.profile.namespace}`}
          </div>
        </div>
        <span className="flex shrink-0 items-center gap-1.5">
          <SveltosTargetBadge state={profile.delivery?.state ?? 'unknown'} />
          {profile.delivery?.hasDrift && !profile.delivery?.driftReconciled && (
            <Badge severity="warning" size="sm">Drift</Badge>
          )}
        </span>
        {showWorkloadHealth && (
          <div className="min-w-0 max-w-56">
            {workloadHealth && (
              <WorkloadHealthCell
                health={workloadHealth}
                onLinkClick={
                  host.onOpenWorkloadHealth && workloadHealth.href
                    ? event => host.onOpenWorkloadHealth!(workloadHealth.href!, event)
                    : undefined
                }
              />
            )}
          </div>
        )}
        {(() => {
          const cleanupNote = profile.delivery && sveltosActiveCleanupBehaviorLabel({ ...profile.delivery, stopMatchingBehavior: profile.stopMatchingBehavior })
          const inlineReason = [cleanupNote, firstSveltosReasonLine(profile.delivery?.reason)]
            .filter(Boolean)
            .join(' · ')
          if (!inlineReason) return null
          return (
            <p
              title={profile.delivery?.reason || cleanupNote}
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
              isOpen={open}
              host={host}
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
                  <RecordedProfileTargeting profile={profile} targetApiKey={targetApiKey} host={host} />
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
  isOpen,
  host,
}: {
  profile: SveltosClusterProfileRow
  target: SveltosRef
  isOpen: boolean
  host: SveltosClusterDetailHost
}) {
  const kindPlural = profile.profile.kind === 'ClusterProfile' ? 'clusterprofiles' : 'profiles'
  const dryRun = profile.syncMode === 'DryRun'
  const evidence = host.useTargetEvidence(
    { kind: kindPlural, namespace: profile.profile.namespace ?? '', name: profile.profile.name },
    target,
    { enabled: isOpen, isOpen, dryRun },
  )
  const resolved = evidence.target
  const unsupportedNote = evidence.unsupportedNote
  const evidenceError = unsupportedNote ? undefined : evidence.error

  const summaryAction = profile.delivery?.summaryRef && host.onOpenResource ? (
    <button
      type="button"
      onClick={() => host.onOpenResource!({
        kind: 'clustersummaries',
        group: SVELTOS_CONFIG_GROUP,
        namespace: profile.delivery?.summaryRef!.namespace ?? '',
        name: profile.delivery!.summaryRef!.name,
      })}
      className="inline-flex items-center gap-1 text-accent-text hover:underline"
    >
      <ExternalLink className="h-3 w-3" aria-hidden />
      Open ClusterSummary
    </button>
  ) : undefined

  const renderAppliedResource = createHostAppliedResourceRenderer(host, target, linkClass)
  const renderAppliedChart = createHostAppliedChartRenderer(host, target, linkClass)

  if (resolved) {
    const targetMeta = host.resolveTargetMeta?.(target, resolved)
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
              const route = profileRouteTarget(profile.profile.kind, profile.profile.namespace ?? '', dep, target)
              if (host.onNavigateDetail) {
                host.onNavigateDetail(route)
                return
              }
              const href = host.resolveDetailLink?.(route)?.href
              if (href) window.location.assign(href)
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
        {targetMeta?.renderWorkloadHealth?.(resolved)}
        <div className={dryRun ? host.sensitiveClassName : undefined}>
          <SveltosTargetEvidence
            target={target}
            dryRun={dryRun}
            rolloutPosition={resolved.rolloutPosition}
            applied={resolved.applied}
            plan={resolved.plan}
            error={evidenceError}
            unsupportedNote={unsupportedNote}
            renderAppliedResource={renderAppliedResource}
            renderAppliedChart={renderAppliedChart}
          />
        </div>
      </div>
    )
  }

  const isProblem = SVELTOS_PROBLEM_STATES.has(profile.delivery?.state ?? 'unknown')
  return (
    <div className="flex flex-col gap-2 text-xs">
      {profile.delivery?.reason && (
        isProblem ? (
          <AlertBanner
            variant="error"
            className="mb-0"
            title={
              <span className="inline-flex flex-wrap items-center gap-2 text-xs font-semibold">
                <span>{profile.profile.name}</span>
                <SveltosTargetBadge state={profile.delivery?.state ?? 'unknown'} />
              </span>
            }
          >
            <p className="mt-1 whitespace-pre-wrap break-words font-mono text-[11px] text-theme-text-primary">
              {profile.delivery?.reason}
            </p>
            {profile.delivery?.lastApplied && (
              <p className="mt-1.5 text-[11px] text-theme-text-tertiary">
                Last applied <TimeValue timestamp={profile.delivery?.lastApplied} />
              </p>
            )}
          </AlertBanner>
        ) : (
          <p className="text-theme-text-secondary">{profile.delivery?.reason}</p>
        )
      )}
      {profile.delivery?.rolloutPosition === 'previous' && (
        <p className="text-theme-text-secondary">
          Sveltos still has the previous profile spec for this cluster.
        </p>
      )}
      {profile.delivery?.hasDrift && (
        <p className="text-theme-text-secondary">
          {profile.delivery?.driftReconciled ? 'Drift was detected and Sveltos has reapplied the profile since.' : 'Drift detected; not reapplied yet.'}
        </p>
      )}
      {!profile.delivery?.reason && profile.delivery?.lastApplied && (
        <p className="text-theme-text-tertiary">
          Last applied <TimeValue timestamp={profile.delivery?.lastApplied} />
        </p>
      )}
      {evidence.loading && (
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
  appliedState,
  namespace,
  target,
  host,
}: {
  appliedState: ReturnType<SveltosClusterDetailHost['useClusterApplied']>
  namespace: string
  target: SveltosRef
  host: SveltosClusterDetailHost
}) {
  if (appliedState.unsupportedNote) {
    return (
      <AlertBanner
        variant="info"
        title="Applied objects need a newer Radar"
        message={appliedState.unsupportedNote}
      />
    )
  }
  if (appliedState.support === 'unknown') {
    return null
  }
  if (appliedState.loading && !appliedState.data) {
    return <PaneLoader label="Loading applied objects…" />
  }
  if (appliedState.error) {
    return (
      <AlertBanner
        variant="warning"
        title="Radar couldn't read the applied record"
        message={appliedState.error}
      />
    )
  }

  const appliedData = appliedState.data
  const configCoverage = appliedData?.coverage?.clusterconfigurations
  const configGap = hasCoverageGap(configCoverage)
  const groups = appliedData?.applied?.items ?? []
  const omittedGroups = Math.max(0, (appliedData?.applied?.total ?? 0) - groups.length)
  const renderAppliedResource = createHostAppliedResourceRenderer(host, target, linkClass)
  const renderAppliedChart = createHostAppliedChartRenderer(host, target, linkClass)

  const populatedGroups: typeof groups = []
  const specialGroups: typeof groups = []
  const emptyGroups: typeof groups = []
  for (const group of groups) {
    const resourceCount = group.resources?.total ?? group.resources?.items.length ?? 0
    const chartCount = group.charts?.total ?? group.charts?.items.length ?? 0
    const totalRecorded = resourceCount + chartCount
    const hasItems = (group.resources?.items.length ?? 0) + (group.charts?.items.length ?? 0) > 0
    const groupState = group.appliedState ?? 'recorded'
    const cutByBudget = groupState === 'recorded' && !hasItems && (totalRecorded > 0 || Boolean((sveltosPageTruncated(group.resources) || sveltosPageTruncated(group.charts))))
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
      {(omittedGroups ?? 0) > 0 && (
        <p role="status" className="text-xs text-theme-text-tertiary">
          {omittedGroups} more {omittedGroups === 1 ? 'profile' : 'profiles'} applied objects here but didn't fit the response size limit.
        </p>
      )}
      {(omittedGroups > 0 || groups.some(group => sveltosPageTruncated(group.resources) || sveltosPageTruncated(group.charts))) && (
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
                const profileLink = host.resolveDetailLink?.(
                  profileRouteTarget(group.profile!.kind, group.profile!.namespace ?? '', group.profile!.name, target),
                )
                const profileLabel = group.profile!.namespace ? `${group.profile!.namespace}/${group.profile!.name}` : group.profile!.name
                const resourceCount = group.resources?.total ?? group.resources?.items.length ?? 0
                const chartCount = group.charts?.total ?? group.charts?.items.length ?? 0
                const totalRecorded = resourceCount + chartCount
                const recordedSummary = [
                  chartCount > 0 && pluralize(chartCount, 'Helm release'),
                  resourceCount > 0 && pluralize(resourceCount, 'object'),
                ].filter(Boolean).join(' · ')
                const hasItems = (group.resources?.items.length ?? 0) + (group.charts?.items.length ?? 0) > 0
                const groupState = group.appliedState ?? 'recorded'
                const cutByBudget = groupState === 'recorded' && !hasItems && (totalRecorded > 0 || Boolean((sveltosPageTruncated(group.resources) || sveltosPageTruncated(group.charts))))

                return (
                  <li
                    key={`${group.profile!.kind}/${group.profile!.namespace ?? ''}/${group.profile!.name}`}
                    className="space-y-2.5 rounded-xl border border-theme-border bg-theme-surface p-4 shadow-theme-sm"
                  >
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div className="flex flex-wrap items-center gap-2 text-sm font-medium text-theme-text-primary">
                        <Badge kind={group.profile!.kind} size="sm">{group.profile!.kind}</Badge>
                        <SveltosHostLinkElement link={profileLink} className={linkClass}>
                          {profileLabel}
                        </SveltosHostLinkElement>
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
                        resources={group.resources?.items}
                        charts={group.charts?.items}
                        target={target}
                        renderAppliedResource={renderAppliedResource}
                        renderAppliedChart={renderAppliedChart}
                      />
                    )}

                    {(sveltosPageTruncated(group.resources) || sveltosPageTruncated(group.charts)) && !cutByBudget && (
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
              profiles={emptyGroups.flatMap(group => group.profile ? [group.profile] : [])}
              label="Nothing recorded for:"
              renderProfile={profile => {
                const profileLink = host.resolveDetailLink?.(
                  profileRouteTarget(profile.kind, profile.namespace ?? '', profile.name, target),
                )
                const profileLabel = profile.namespace ? `${profile.namespace}/${profile.name}` : profile.name
                return (
                  <SveltosHostLinkElement link={profileLink} className={linkClass}>
                    {profileLabel}
                  </SveltosHostLinkElement>
                )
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
  host,
}: {
  profile: SveltosClusterProfileRow
  targetApiKey: string
  host: SveltosClusterDetailHost
}) {
  const kindPlural = profile.profile.kind === 'ClusterProfile' ? 'clusterprofiles' : 'profiles'
  const explain = host.useExplainTarget(
    { kind: kindPlural, namespace: profile.profile.namespace ?? '', name: profile.profile.name },
    targetApiKey,
    true,
  )

  if (explain.unsupportedNote) {
    return (
      <div role="status" className="text-xs text-theme-text-secondary">
        {explain.unsupportedNote}
      </div>
    )
  }
  if (explain.support === 'unknown' || explain.loading) {
    return <PaneLoader label="Checking targeting evidence…" />
  }
  if (explain.error) {
    return (
      <p role="status" className="text-xs text-theme-text-secondary">
        {explain.error || 'Radar couldn’t explain targeting for this profile.'}
      </p>
    )
  }
  return explain.explanation ? <SveltosTargetingEvidence explanation={explain.explanation} /> : null
}

function NonTargetingProfilesPanel({
  open,
  onClose,
  host,
}: {
  open: boolean
  onClose: () => void
  host: SveltosClusterDetailHost
}) {
  const { panelId } = useDisclosure(open)
  const [query, setQuery] = useState('')
  const state = host.useClusterNonTargeting(query, open)
  const items = state.items
  const total = state.total ?? items.length
  const pageLimit = state.limit ?? 50
  const remaining = state.nextOffset !== undefined
    ? Math.max(1, total - state.nextOffset)
    : Math.max(1, total - items.length)
  const setGaps = state.setGaps ?? []

  return (
    <Collapse open={open} id={panelId} unmountOnExit>
      <section className="space-y-2.5 rounded-xl border border-theme-border bg-theme-surface p-4 shadow-theme-sm">
        <div className="flex items-center justify-between gap-2">
          <div className="flex items-center gap-1.5 text-sm font-medium text-theme-text-primary">
            <CollapseChevron open={open} className="h-4 w-4 text-theme-text-tertiary" />
            <span>
              Not targeting this cluster
              {state.loaded !== false && !state.loading && state.support !== 'unknown' && !state.unsupportedNote && !state.error && !query.trim() && ` · ${total} readable`}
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

        {state.unsupportedNote ? (
          <div role="status" className="text-xs text-theme-text-secondary">
            {state.unsupportedNote}
          </div>
        ) : state.support === 'unknown' ? (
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
            {state.loading && items.length === 0 ? (
              <PaneLoader label="Loading non-targeting profiles…" />
            ) : state.error && items.length === 0 ? (
              <p role="status" className="text-xs text-theme-text-secondary">
                {state.error || 'Radar couldn’t load non-targeting profiles.'}
              </p>
            ) : items.length > 0 ? (
              <ul className="divide-y divide-theme-border rounded-lg border border-theme-border bg-theme-base">
                {items.map(item => (
                  <NonTargetingProfileRow
                    key={`${item.profile.kind}/${item.profile.namespace}/${item.profile.name}`}
                    item={item}
                  />
                ))}
              </ul>
            ) : total > 0 ? (
              <p role="status" className="text-xs text-theme-text-secondary">
                {state.hasMore
                  ? `${total} ${total === 1 ? 'profile doesn’t' : 'profiles don’t'} target this cluster; their details didn’t fit in this response. Load them one page at a time.`
                  : `${total} ${total === 1 ? 'profile doesn’t' : 'profiles don’t'} target this cluster, but ${total === 1 ? 'its details' : 'their details'} didn’t fit in the response budget.`}
              </p>
            ) : (
              <p className="text-xs text-theme-text-secondary">
                {query.trim() ? 'No profiles match the filter.' : 'No readable profiles to explain.'}
              </p>
            )}
            {items.length > 0 && state.error && (
              <p role="status" className="text-xs text-theme-text-secondary">
                {state.error || 'Radar couldn’t load more non-targeting profiles.'}
              </p>
            )}
            {state.hasMore && state.onLoadMore && (
              <button
                type="button"
                disabled={state.loadingMore}
                onClick={state.onLoadMore}
                className={`${linkClass} text-xs disabled:opacity-50`}
              >
                {state.loadingMore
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

function NonTargetingProfileRow({ item }: { item: SveltosClusterProfileRow }) {
  const [open, setOpen] = useState(false)
  const { buttonProps, panelId } = useDisclosure(open)
  const { profile: { name, namespace }, explanation } = item
  if (!explanation) return null
  const summary = explanation.recorded === 'notEvaluated'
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
