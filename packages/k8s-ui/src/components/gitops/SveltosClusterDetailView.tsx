import type { ReactNode } from 'react'
import { useId, useMemo, useState } from 'react'
import { AlertTriangle, ExternalLink, FileCode2, Layers, Package, Tag } from 'lucide-react'
import { clsx } from 'clsx'
import yaml from 'yaml'
import { Badge } from '../ui/Badge'
import { CodeViewer } from '../ui/CodeViewer'
import { Collapse, CollapseChevron, disclosurePanelId, useDisclosure } from '../ui/Collapse'
import { AlertBanner, KeyValueBadgeList } from '../ui/drawer-components'
import { PaneLoader } from '../ui/PaneLoader'
import { TimeValue } from '../ui/ScheduleValue'
import { hasCoverageGap } from '../../utils/resource-coverage'
import { pluralize } from '../../utils/pluralize'
import { boundedCountLabel } from '../../utils/resource-coverage'
import { GitOpsDetailFact, GitOpsDetailHeader, GitOpsDetailTabBar, type GitOpsDetailTabItem } from './GitOpsDetailHeader'
import { SveltosClusterConnectionBadges } from './SveltosClusterTable'
import { SveltosRefreshNotice, SveltosRetryButton } from './SveltosRefreshNotice'
import { SveltosStateFilter } from './SveltosStateFilter'
import { hasSveltosFailureDetails, SveltosTargetDetailDiagnostics } from './SveltosTargetDiagnostics'
import { SveltosAppliedList, SveltosEmptyAppliedProfilesLine, SveltosTargetEvidence } from './SveltosTargetEvidence'
import { SVELTOS_FILTER_THRESHOLD, SVELTOS_ROW_COLUMNS, SveltosRowHeader, SveltosRowHealth, SveltosRowReason, SveltosTargetBadge } from './SveltosTargetList'
import { SveltosTargetingEvidence } from './SveltosTargetingEvidence'
import { isGitOpsWorkloadUnhealthy, summarizeUnhealthyWorkloadHealth } from './workload-health'
import {
  SVELTOS_CONFIG_GROUP,
  SVELTOS_STATE_LABEL,
  SVELTOS_STATE_ORDER,
  SVELTOS_STATE_TONE,
  isSveltosClusterNotConnected,
  formatSveltosTargetParam,
  formatSveltosAppliedSummary,
  sveltosPageTruncated,
} from './sveltos-display'
import type {
  SveltosClusterDetail,
  SveltosRef,
  SveltosClusterProfileRow,
  SveltosTargetState,
} from '../../types/sveltos'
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
  onReadRetry?: () => void
  readErrorAction?: ReactNode
  refreshError?: { message: string; lastUpdatedAt?: number; onRetry?: () => void }
  unsupportedNote?: ReactNode
  readErrorTitle?: string
  tooLarge?: boolean
  tooLargeMessage?: string
  host: SveltosClusterDetailHost
}

function formatUnevaluatedProfiles(count: number): string {
  return count === 1
    ? "1 paused profile's targets not evaluated"
    : `${count} paused profiles' targets not evaluated`
}

function profileRouteTarget(
  kind: SveltosClusterProfileRow['profile']['kind'],
  namespace: string,
  name: string,
  target: SveltosRef,
) {
  return {
    kind,
    group: SVELTOS_CONFIG_GROUP,
    namespace,
    name,
    target: formatSveltosTargetParam(target),
  }
}

export function SveltosClusterDetailView({
  target,
  detail,
  loading = false,
  error,
  onReadRetry,
  readErrorAction,
  refreshError,
  unsupportedNote,
  readErrorTitle,
  tooLarge = false,
  tooLargeMessage,
  host,
}: SveltosClusterDetailViewProps) {
  const { namespace = '', name } = target
  const capi = target.kind === 'Cluster'
  const targetApiKey = formatSveltosTargetParam(target)
  const [tab, setTab] = useState<SveltosClusterDetailTab>('Profiles')
  const [labelsOpen, setLabelsOpen] = useState(false)
  const labelsDisclosure = useDisclosure(labelsOpen)
  const [profileQuery, setProfileQuery] = useState('')
  const [unhealthyOnly, setUnhealthyOnly] = useState(false)
  const [stateFilter, setStateFilter] = useState<SveltosTargetState | undefined>()
  const [expandedProfiles, setExpandedProfiles] = useState<ReadonlySet<string>>(new Set())
  const targetPanelBase = useId()

  const appliedState = host.useClusterApplied(tab === 'Applied' && Boolean(detail))
  const rawYaml = host.useRawYaml(tab === 'YAML' && Boolean(detail))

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
  const displayName = host.resolveTargetMeta?.(target)?.displayName
  const unevaluatedProfiles = reg?.unevaluatedProfiles ?? 0
  const profileCount = reg?.profileCount ?? detail?.profiles.total ?? 0
  const profilesPartial = Boolean(reg?.profilesPartial)
  const profilesIncomplete = profilesPartial || unevaluatedProfiles > 0
  const profilesBoundText = profilesIncomplete && !profileCount
    ? 'Unknown'
    : boundedCountLabel(profileCount, profilesIncomplete)

  const labelEntries = Object.entries(reg?.labels ?? {})
  const delivery = reg?.delivery
  const deliveryIncomplete = profilesIncomplete || Boolean(reg?.partial || unread.length > 0 || delivery?.certainty === 'lower_bound')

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

  const headerFacts = reg ? (
    <div className="flex min-w-0 flex-[1_1_28rem] flex-wrap items-center gap-x-3 gap-y-1 text-[11px] text-theme-text-tertiary">
      <GitOpsDetailFact label="Kubernetes" value={reg.kubernetesVersion || 'Unknown'} />
      {reg.ref.uid && !capi && <GitOpsDetailFact label="Connection mode" value={reg.pullMode ? 'Pull' : 'Push'} />}
      {displayName && <GitOpsDetailFact label="Registration" value={`${namespace}/${name}`} />}
      {reg.registrationState === 'unreadable' && (
        <GitOpsDetailFact label="Registration" value="Not readable" />
      )}
      {reg.registrationState === 'not_registered' && (
        <GitOpsDetailFact label="Registration" value="Not registered" />
      )}
      {reg.registrationState === 'unknown' && (
        <GitOpsDetailFact label="Registration" value="Unknown" />
      )}
      {(labelEntries.length > 0 || host.registrationDetails) && (
        <button
          type="button"
          {...labelsDisclosure.buttonProps}
          onClick={() => setLabelsOpen(value => !value)}
          className="inline-flex items-center gap-1 text-accent-text hover:underline"
        >
          <Tag className="h-3 w-3" aria-hidden />
          <span>{host.registrationDetails ? 'Registration details' : `Labels (${labelEntries.length})`}</span>
          <CollapseChevron open={labelsOpen} className="h-3 w-3" />
        </button>
      )}
    </div>
  ) : undefined

  const headerActions = host.onOpenResource && (reg ? !reg.registrationState : !loading && tooLarge) ? (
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

  const headerFooter = reg && (labelEntries.length > 0 || host.registrationDetails || Boolean(detail?.envelopeTruncated?.length)) ? (
    <>
      {(labelEntries.length > 0 || host.registrationDetails) && (
        <Collapse open={labelsOpen} id={labelsDisclosure.panelId}>
          <div className="mt-2 border-t border-theme-border-subtle pt-2">
            {host.registrationDetails}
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
      const state = p.targetDelivery?.state
      if (state && state !== 'cleanup') map.set(state, (map.get(state) ?? 0) + 1)
    }
    return map
  }, [detail?.profiles.items])

  const chipStates = SVELTOS_STATE_ORDER.filter(state => profileStateCounts.has(state) || state === stateFilter)

  const { count: unhealthyCount, tone: unhealthyTone } = summarizeUnhealthyWorkloadHealth(detail?.profiles.items.map(profile => profile.workloadHealth) ?? [])
  const truncated = detail ? sveltosPageTruncated(detail.profiles) : false
  const delivered = delivery ? delivery.counts.delivered ?? 0 : profileStateCounts.get('delivered') ?? 0
  const deliverySummary = delivery?.certainty === 'unknown' || (deliveryIncomplete && !delivered)
    ? 'Delivery unknown'
    : `${boundedCountLabel(delivered, deliveryIncomplete)} of ${boundedCountLabel(profileCount, deliveryIncomplete)} delivered`
  const filtering = Boolean(profileQuery || stateFilter || unhealthyOnly)
  const clearProfileFilters = () => {
    setProfileQuery('')
    setStateFilter(undefined)
    setUnhealthyOnly(false)
  }

  const filteredProfiles = useMemo(() => {
    const list = detail?.profiles.items ?? []
    const needle = profileQuery.trim().toLowerCase()
    return list.filter(profile => {
      if (stateFilter && profile.targetDelivery?.state !== stateFilter) return false
      if (unhealthyOnly && !isGitOpsWorkloadUnhealthy(profile.workloadHealth)) return false
      if (!needle) return true
      const fullName = `${profile.profile.namespace ? `${profile.profile.namespace}/` : ''}${profile.profile.name}`
      return fullName.toLowerCase().includes(needle) || profile.profile.kind.toLowerCase().includes(needle)
    }).sort((a, b) =>
      Number(b.targetDelivery?.state === 'failed' || b.targetDelivery?.state === 'conflict') -
      Number(a.targetDelivery?.state === 'failed' || a.targetDelivery?.state === 'conflict') ||
      Number(isGitOpsWorkloadUnhealthy(b.workloadHealth)) - Number(isGitOpsWorkloadUnhealthy(a.workloadHealth)),
    )
  }, [detail?.profiles.items, profileQuery, stateFilter, unhealthyOnly])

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
        onNavigateRoot={host.onNavigateBack}
        breadcrumbs={[{
          label: 'Clusters',
          onClick: host.onNavigateClustersBack,
          title: 'Back to managed clusters',
        }]}
        title={displayName || `${namespace}/${name}`}
        badges={headerBadges}
        toolLabel="Sveltos"
        kindLabel={capi ? 'Cluster API' : 'SveltosCluster'}
        afterChip={host.contextChip}
        freshness={reg?.ref.kind === 'SveltosCluster' && reg.pullMode && reg.agentLastReportTime ? (
          <>Agent reported <TimeValue timestamp={reg.agentLastReportTime} /></>
        ) : undefined}
        facts={headerFacts}
        actions={headerActions}
        footer={headerFooter}
      />

      {!detail && unsupportedNote ? (
        <div className="p-5">
          <AlertBanner
            variant="info"
            title="Sveltos cluster details need a newer Radar"
            message={unsupportedNote}
          />
        </div>
      ) : loading && !detail ? (
        <PaneLoader label="Loading cluster registration…" className="flex-1" />
      ) : !detail && tooLarge ? (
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
            title={readErrorTitle ?? 'Could not read the cluster registration'}
            message={error}
            action={readErrorAction ?? (onReadRetry && <SveltosRetryButton onRetry={onReadRetry} />)}
          />
        </div>
      ) : (
        <>
          {refreshError && (
            <div className="px-4 py-2"><SveltosRefreshNotice {...refreshError} /></div>
          )}
          {reg?.reason && (
            <AlertBanner
              variant={isSveltosClusterNotConnected(reg) ? 'error' : 'warning'}
              title={isSveltosClusterNotConnected(reg) ? 'Sveltos reported a cluster connection problem' : 'Sveltos connection message'}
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
          {reg?.registrationState === 'not_registered' && (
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
                  {detail.profiles.items.length > 0 && (
                    <div className="flex flex-wrap items-center gap-2 text-xs text-theme-text-secondary">
                      <span className="font-medium text-theme-text-primary">{deliverySummary}</span>
                      {chipStates.length > 1 && (
                        <>
                          {truncated && <span className="text-[11px] text-theme-text-tertiary">Shown rows:</span>}
                          <SveltosStateFilter
                            label={truncated ? 'Filter shown targeting profiles by delivery state' : 'Filter targeting profiles by delivery state'}
                            items={chipStates.map(state => ({
                              state,
                              label: SVELTOS_STATE_LABEL[state].toLowerCase(),
                              count: boundedCountLabel(profileStateCounts.get(state) ?? 0, !truncated && profilesIncomplete),
                              tone: SVELTOS_STATE_TONE[state].dot,
                            }))}
                            selected={stateFilter}
                            onSelect={state => { setStateFilter(state); setUnhealthyOnly(false) }}
                          />
                        </>
                      )}
                      {(unhealthyCount > 0 || unhealthyOnly) && (
                        <SveltosStateFilter
                          label="Filter targeting profiles by workload health"
                          items={[{ state: 'unhealthy', label: 'unhealthy', count: boundedCountLabel(unhealthyCount, profilesIncomplete || truncated), tone: unhealthyTone }]}
                          selected={unhealthyOnly ? 'unhealthy' : undefined}
                          onSelect={state => { setUnhealthyOnly(Boolean(state)); setStateFilter(undefined) }}
                        />
                      )}
                      {(detail.profiles.items.length > SVELTOS_FILTER_THRESHOLD || profileQuery) && (
                        <input
                          type="search"
                          value={profileQuery}
                          onChange={event => setProfileQuery(event.target.value)}
                          placeholder={profilesIncomplete || truncated ? 'Filter targeting profiles…' : `Filter ${pluralize(detail.profiles.items.length, 'targeting profile')}…`}
                          aria-label="Filter targeting profiles"
                          className="w-56 rounded-md border border-theme-border bg-theme-surface px-2.5 py-1.5 text-xs"
                        />
                      )}
                      {filtering && <button type="button" onClick={clearProfileFilters} className="text-accent-text hover:underline">Clear</button>}
                      <span role="status">
                        Showing {filteredProfiles.length} of {boundedCountLabel(detail.profiles.total, profilesIncomplete)}
                        {truncated && ' · response size limit reached'}
                      </span>
                    </div>
                  )}

                  {unevaluatedProfiles > 0 && detail.profiles.items.length > 0 && (
                    <p className="text-xs text-theme-text-tertiary">{formatUnevaluatedProfiles(unevaluatedProfiles)}.</p>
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
                      {labelEntries.length > 0 && (
                        <div className="mt-3 space-y-1">
                          <p className="text-xs text-theme-text-secondary">Registration labels</p>
                          <KeyValueBadgeList items={detail.registration.labels} />
                        </div>
                      )}
                    </div>
                  ) : filteredProfiles.length === 0 ? (
                    <p className="text-xs text-theme-text-tertiary">
                      No targeting profiles match the current filters.
                    </p>
                  ) : (
                    <>
                      {!host.resolveTargetMeta && !detail.registration.workloadHealth && (
                        <p className="text-xs text-theme-text-secondary">Connect the target cluster to Radar Hub to view its workload health.</p>
                      )}
                      <ul className="divide-y divide-theme-border rounded-xl border border-theme-border bg-theme-surface shadow-theme-sm">
                        <SveltosRowHeader name="Profile" />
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
                              host={host}
                            />
                          )
                        })}
                      </ul>
                    </>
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
                rawYaml.loading && !rawYaml.data ? (
                  <PaneLoader label="Loading cluster YAML…" />
                ) : rawYaml.data ? (
                  <div className={host.sensitiveClassName}>
                    {rawYaml.error && <SveltosRefreshNotice message={rawYaml.error} onRetry={rawYaml.onRetry} />}
                    <CodeViewer
                      code={yaml.stringify(rawYaml.data, { lineWidth: 0 })}
                      language="yaml"
                      theme={host.codeTheme}
                      showLineNumbers
                    />
                  </div>
                ) : (
                  <AlertBanner variant="warning" title="Could not read the cluster YAML" message={rawYaml.error} action={rawYaml.onRetry && <SveltosRetryButton onRetry={rawYaml.onRetry} />} />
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
  host,
}: {
  profile: SveltosClusterProfileRow
  target: SveltosRef
  targetApiKey: string
  open: boolean
  panelId: string
  onToggle: () => void
  host: SveltosClusterDetailHost
}) {
  const profileLink = host.resolveDetailLink(profileRouteTarget(profile.profile.kind, profile.profile.namespace ?? '', profile.profile.name, target))
  const [whyOpen, setWhyOpen] = useState(false)
  const whyDisclosure = useDisclosure(whyOpen)

  const workloadHealth = profile.workloadHealth
  const kind = profile.profile.kind === 'ClusterProfile' ? 'clusterprofiles' : 'profiles'
  const evidence = host.useTargetEvidence(
    { kind, namespace: profile.profile.namespace ?? '', name: profile.profile.name },
    target,
    { enabled: open, isOpen: open, dryRun: profile.syncMode === 'DryRun' },
  )
  const hideReason = open && hasSveltosFailureDetails(evidence.target)
  return (
    <li>
      <div className={clsx(SVELTOS_ROW_COLUMNS, "text-sm")}>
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
        <span className="flex flex-wrap items-center gap-1">
          <SveltosTargetBadge state={profile.targetDelivery?.state ?? 'unknown'} />
          <ProfileModeBadges profile={profile} state={profile.targetDelivery?.state} />
          {profile.targetDelivery?.rolloutPosition && (profile.targetDelivery.rolloutPosition !== 'waiting' || profile.targetDelivery.state !== 'waiting') && (
            <Badge severity="neutral" size="sm">Rollout {profile.targetDelivery.rolloutPosition}</Badge>
          )}
          {profile.targetDelivery?.hasDrift && !profile.targetDelivery?.driftReconciled && (
            <Badge severity="warning" size="sm">Drift</Badge>
          )}
        </span>
        <SveltosRowHealth health={workloadHealth} absentReason={profile.syncMode === 'DryRun'
          ? 'Dry run · preview only'
          : !workloadHealth && (!host.resolveTargetMeta || profile.targetDelivery?.state !== 'delivered')
            ? 'Workload health has not been observed.'
            : undefined} />
        <SveltosRowReason row={profile.targetDelivery} health={workloadHealth} hideReason={hideReason} resolveConflictLink={owner => host.resolveDetailLink({ ...owner, namespace: owner.namespace ?? '' })} />
      </div>
      <div>
        <Collapse open={open} id={panelId} unmountOnExit>
          <div className="space-y-3 px-3 pb-3.5 pl-12">
            <ClusterProfileDeliveryDiagnostics
              profile={profile}
              target={target}
              evidence={evidence}
              hideReason={hideReason}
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
  evidence,
  hideReason,
  host,
}: {
  profile: SveltosClusterProfileRow
  target: SveltosRef
  evidence: ReturnType<SveltosClusterDetailHost['useTargetEvidence']>
  hideReason: boolean
  host: SveltosClusterDetailHost
}) {
  const dryRun = profile.syncMode === 'DryRun'
  const resolved = evidence.target
  const evidenceError = evidence.error

  const summaryAction = profile.targetDelivery?.summaryRef && host.onOpenResource ? (
    <button
      type="button"
      onClick={() => host.onOpenResource!({
        kind: 'clustersummaries',
        group: SVELTOS_CONFIG_GROUP,
        namespace: profile.targetDelivery?.summaryRef!.namespace ?? '',
        name: profile.targetDelivery!.summaryRef!.name,
      })}
      className="inline-flex items-center gap-1 text-accent-text hover:underline"
    >
      <ExternalLink className="h-3 w-3" aria-hidden />
      Open ClusterSummary
    </button>
  ) : undefined

  const renderAppliedResource = createHostAppliedResourceRenderer(host, target)
  const renderAppliedChart = createHostAppliedChartRenderer(host, target)

  if (resolved) {
    const targetMeta = host.resolveTargetMeta?.(target, resolved)
    return (
      <div className="space-y-2.5">
        <SveltosTargetDetailDiagnostics
          target={resolved}
          rowReason={hideReason ? undefined : profile.targetDelivery?.reason}
          paused={profile.paused}
          resolveDependencyLink={dep => host.resolveDetailLink(
            profileRouteTarget(profile.profile.kind, profile.profile.namespace ?? '', dep, target),
          )}
          summaryAction={summaryAction}
        />
        {resolved.state === 'failed' && resolved.features.some(feature => feature.featureID === 'Helm' && feature.failing) && (
          <p className="text-xs">
            <SveltosHostLinkElement link={host.resolveDetailLink({
              ...profileRouteTarget(profile.profile.kind, profile.profile.namespace ?? '', profile.profile.name, target),
              tab: 'config',
            })}>Review Helm chart versions in Config</SveltosHostLinkElement>
          </p>
        )}
        {targetMeta?.renderWorkloadHealth?.(resolved)}
        <div className={dryRun ? host.sensitiveClassName : undefined}>
          <SveltosTargetEvidence
            dryRun={dryRun}
            applied={resolved.applied}
            plan={resolved.plan}
            error={evidenceError}
            onRetry={evidence.onRetry}
            renderAppliedResource={renderAppliedResource}
            renderAppliedChart={renderAppliedChart}
          />
        </div>
      </div>
    )
  }

  return (
    <div className="flex flex-col gap-2 text-xs">
      {profile.targetDelivery?.hasDrift && (
        <p className="text-theme-text-secondary">
          {profile.targetDelivery?.driftReconciled ? 'Drift was detected and Sveltos has reapplied the profile since.' : 'Drift detected; not reapplied yet.'}
        </p>
      )}
      {!profile.targetDelivery?.reason && profile.targetDelivery?.lastAppliedTime && (
        <p className="text-theme-text-tertiary">
          Last applied <TimeValue timestamp={profile.targetDelivery?.lastAppliedTime} />
        </p>
      )}
      {evidence.loading && (
        <p className="text-theme-text-tertiary">Loading detailed delivery diagnostics…</p>
      )}
      {evidenceError && (
        <SveltosTargetEvidence
          dryRun={dryRun}
          error={evidenceError}
          onRetry={evidence.onRetry}
        />
      )}
      {summaryAction && <div className="pt-0.5">{summaryAction}</div>}
    </div>
  )
}

function ProfileModeBadges({ profile, state }: {
  profile?: Pick<SveltosClusterProfileRow, 'syncMode' | 'paused' | 'pauseState'>
  state?: SveltosTargetState
}) {
  return <>
    {profile?.syncMode === 'DryRun' && state !== 'dry_run' && <Badge severity="neutral" size="sm">Dry run</Badge>}
    {profile?.paused && state !== 'paused' && <Badge severity="info" size="sm">Paused</Badge>}
  </>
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
  const [query, setQuery] = useState('')
  if (appliedState.loading && !appliedState.data) {
    return <PaneLoader label="Loading applied objects…" />
  }
  if (!appliedState.data && appliedState.error) {
    return (
      <AlertBanner
        variant="warning"
        title="Radar couldn't read the applied record"
        message={appliedState.error}
        action={appliedState.onRetry && <SveltosRetryButton onRetry={appliedState.onRetry} />}
      />
    )
  }

  const appliedData = appliedState.data
  if (!appliedData) return null
  const configCoverage = appliedData?.coverage?.clusterconfigurations
  const configGap = hasCoverageGap(configCoverage)
  const groups = appliedData?.applied?.items ?? []
  const omittedGroups = Math.max(0, (appliedData?.applied?.total ?? 0) - groups.length)
  const renderAppliedResource = createHostAppliedResourceRenderer(host, target)
  const renderAppliedChart = createHostAppliedChartRenderer(host, target)

  const profileModes = (ref: SveltosRef | undefined) => appliedData.profiles.items.find(({ profile }) =>
    profile.kind === ref?.kind && (profile.namespace ?? '') === (ref?.namespace ?? '') && profile.name === ref?.name &&
    (!ref?.uid || profile.uid === ref.uid),
  )
  const groupFacts = groups.map(group => {
    const resourceCount = group.resources?.total ?? group.resources?.items.length ?? 0
    const chartCount = group.charts?.total ?? group.charts?.items.length ?? 0
    const totalRecorded = resourceCount + chartCount
    const hasItems = (group.resources?.items.length ?? 0) + (group.charts?.items.length ?? 0) > 0
    const groupState = group.appliedState ?? 'recorded'
    const truncated = sveltosPageTruncated(group.resources) || sveltosPageTruncated(group.charts)
    const cutByBudget = groupState === 'recorded' && !hasItems && (totalRecorded > 0 || truncated)
    const special = !hasItems && (groupState === 'owner_mismatch' || groupState === 'unavailable' || cutByBudget)
    return { group, resources: group.resources?.items, charts: group.charts?.items, resourceCount, chartCount, hasItems, groupState, cutByBudget, special, truncated }
  })
  const needle = query.trim().toLowerCase()
  const matches = (parts: (string | undefined)[]) => parts.filter(Boolean).join(' ').toLowerCase().includes(needle)
  const visibleGroups = groupFacts.flatMap(facts => {
    const { group } = facts
    if (!needle || matches([group.profile?.kind, group.profile?.namespace, group.profile?.name])) return [facts]
    const resources = group.resources?.items.filter(({ ref }) => matches([ref.kind, ref.namespace, ref.name]))
    const charts = group.charts?.items.filter(chart => matches([chart.releaseNamespace, chart.releaseName, chart.chartVersion]))
    if (!resources?.length && !charts?.length) return []
    return [{
      ...facts,
      resources,
      charts,
      resourceCount: resources?.length ?? 0,
      chartCount: charts?.length ?? 0,
    }]
  })
  const populatedGroups = visibleGroups.filter(facts => facts.hasItems)
  const specialGroups = visibleGroups.filter(facts => facts.special)
  const cardGroups = [...populatedGroups, ...specialGroups]
  const emptyGroups = visibleGroups.filter(facts => !facts.hasItems && !facts.special)

  return (
    <div className="space-y-3">
      {appliedState.error && <SveltosRefreshNotice message={appliedState.error} onRetry={appliedState.onRetry} />}
      <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-theme-text-tertiary">
        <span>Previously applied objects recorded by Sveltos. Profile badges show the current mode.</span>
        {groups.length > 0 && (
          <input
            type="search"
            aria-label="Filter recorded inventory"
            placeholder="Filter by profile or object…"
            value={query}
            onChange={event => setQuery(event.target.value)}
            className="w-56 rounded-md border border-theme-border bg-theme-surface px-2.5 py-1.5 text-xs"
          />
        )}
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
      {(omittedGroups > 0 || groupFacts.some(facts => facts.truncated)) && (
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
      ) : visibleGroups.length === 0 ? (
        <p role="status" className="text-xs text-theme-text-secondary">No shown inventory matches.</p>
      ) : (
        <>
          {cardGroups.length > 0 && (
            <ul className="space-y-3">
              {cardGroups.map(({ group, resources, charts, resourceCount, chartCount, groupState, cutByBudget, truncated }) => {
                const totalRecorded = resourceCount + chartCount
                const profileLink = host.resolveDetailLink(
                  profileRouteTarget(group.profile!.kind, group.profile!.namespace ?? '', group.profile!.name, target),
                )
                const profileLabel = group.profile!.namespace ? `${group.profile!.namespace}/${group.profile!.name}` : group.profile!.name
                const recordedSummary = formatSveltosAppliedSummary(resourceCount, chartCount)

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
                        <ProfileModeBadges profile={profileModes(group.profile)} />
                      </div>
                      {groupState === 'recorded' && totalRecorded > 0 && (
                        <span className="text-xs text-theme-text-tertiary">
                          {recordedSummary}
                        </span>
                      )}
                      {groupState === 'owner_mismatch' && (
                        <Badge severity="warning" size="sm">Owner mismatch</Badge>
                      )}
                      {groupState === 'unavailable' && (
                        <Badge severity="warning" size="sm">Unreadable</Badge>
                      )}
                    </div>

                    {group.historical && (
                      <p className="text-xs text-theme-text-secondary">
                        Recorded before the current cluster registration; awaiting reconciliation.
                      </p>
                    )}
                    {groupState === 'owner_mismatch' ? (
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
                        resources={resources}
                        charts={charts}
                        renderAppliedResource={group.historical ? undefined : renderAppliedResource}
                        renderAppliedChart={group.historical ? undefined : renderAppliedChart}
                      />
                    )}

                    {truncated && !cutByBudget && (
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
              profiles={emptyGroups.flatMap(({ group }) => group.profile ? [group.profile] : [])}
              label="Nothing recorded for:"
              renderProfile={profile => {
                const profileLink = host.resolveDetailLink(
                  profileRouteTarget(profile.kind, profile.namespace ?? '', profile.name, target),
                )
                const profileLabel = profile.namespace ? `${profile.namespace}/${profile.name}` : profile.name
                return (
                  <SveltosHostLinkElement link={profileLink} className={linkClass}>
                    {profileLabel}
                    <ProfileModeBadges profile={profileModes(profile)} />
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

  if (!explain.explanation && explain.loading) {
    return <PaneLoader label="Checking targeting evidence…" />
  }
  if (!explain.explanation && explain.error) {
    return (
      <p role="status" className="text-xs text-theme-text-secondary">
        {explain.error}{' '}<SveltosRetryButton onRetry={explain.onRetry} />
      </p>
    )
  }
  return explain.explanation ? (
    <>
      {explain.error && <SveltosRefreshNotice message={explain.error} onRetry={explain.onRetry} />}
      <SveltosTargetingEvidence explanation={explain.explanation} />
    </>
  ) : null
}
