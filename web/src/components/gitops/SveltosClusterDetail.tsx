import { useId, useMemo, useState } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { Server } from 'lucide-react'
import yaml from 'yaml'
import {
  PageHeader, PaneLoader, SVELTOS_CONFIG_GROUP, SveltosClusterConnectionBadges, SveltosClusterMode, SveltosTargetBadge,
  firstSveltosReasonLine, gitOpsRouteForKind, indexSveltosSummaries, kindToPluralWithGroup, readSveltosAppliedGroups,
  sveltosClusterConfigurationName, sveltosClusterConnection, sveltosClusterReadGaps, sveltosProfilesForCluster,
  sveltosTargetParam, sveltosTargetReason,
  type ResourceCoverage, type SelectedResource, type SveltosAppliedGroup,
  type SveltosClusterConfiguration, type SveltosClusterRef, type SveltosClusterSummary, type SveltosProfile,
} from '@skyhook-io/k8s-ui'
import { sveltosTargetKey, type SveltosTargetDelivery } from '@skyhook-io/k8s-ui/components/gitops/sveltos'
import { explainSveltosTargeting, type SveltosRegistration } from '@skyhook-io/k8s-ui/components/gitops/sveltos-why'
import { Collapse, CollapseChevron, disclosurePanelId, useDisclosure } from '@skyhook-io/k8s-ui/components/ui/Collapse'
import { TimeValue } from '@skyhook-io/k8s-ui/components/ui/ScheduleValue'
import { AlertBanner, KeyValueBadgeList, Property, PropertyList } from '@skyhook-io/k8s-ui/components/ui/drawer-components'
import { apiVersionToGroup } from '@skyhook-io/k8s-ui/utils/navigation'
import { pluralize } from '@skyhook-io/k8s-ui/utils/pluralize'
import { resourceCoverageNotice, resourceNarrowedNotice } from '@skyhook-io/k8s-ui/utils/resource-coverage'
import { ApiError, isForbiddenError, isNotFoundError, resourceQueryOptions, useResource } from '../../api/client'
import { getApiBase } from '../../api/config'
import { CodeViewer } from '../ui/CodeViewer'
import { sveltosClustersLocation } from './gitops-navigation'
import { SveltosTargetingEvidence, useSveltosProfileList, useSveltosSets } from './SveltosTargeting'

const tabs = ['Profiles', 'Applied', 'YAML'] as const
const linkClass = 'text-accent-text hover:underline'
const unknown: ResourceCoverage = { status: 'unknown' }
const PAGE = 50

function profilePath(kind: string, namespace: string, name: string, target: SveltosClusterRef) {
  const path = gitOpsRouteForKind(kind, namespace, name, SVELTOS_CONFIG_GROUP)
  return path ? `${path}&target=${encodeURIComponent(sveltosTargetParam(target))}` : undefined
}

function profileKey({ kind, metadata }: SveltosProfile) {
  return `${kind}/${metadata.namespace ?? ''}/${metadata.name}`
}

export function SveltosClusterDetail({ target, onOpenResource }: {
  target: SveltosClusterRef
  onOpenResource: (resource: SelectedResource) => void
}) {
  const navigate = useNavigate()
  const [searchParams] = useSearchParams()
  const { namespace, name } = target
  const capi = target.kind === 'Cluster'
  const [tab, setTab] = useState<(typeof tabs)[number]>('Profiles')
  const [whyOpen, setWhyOpen] = useState(false)
  const whyDisclosure = useDisclosure(whyOpen)
  const [query, setQuery] = useState('')
  const [shown, setShown] = useState(PAGE)
  const [explainedKey, setExplainedKey] = useState<string>()
  const targetPanelBase = useId()
  const cacheScope = getApiBase()
  const resource = useResource<SveltosRegistration>(capi ? 'clusters' : 'sveltosclusters', namespace, name, apiVersionToGroup(target.apiVersion), {
    enabled: !capi || tab === 'YAML' || (tab === 'Profiles' && (whyOpen || explainedKey !== undefined)), cacheScope,
  })
  const clusterResource = resource.data?.kind === target.kind && apiVersionToGroup(resource.data.apiVersion) === apiVersionToGroup(target.apiVersion)
    ? resource.data : undefined
  const registration = clusterResource?.kind === 'SveltosCluster' ? clusterResource : undefined
  const { disconnected, reason } = sveltosClusterConnection(registration)
  const clusterProfiles = useSveltosProfileList<SveltosProfile>('clusterprofiles', [], tab !== 'YAML')
  const profiles = useSveltosProfileList<SveltosProfile>('profiles', [namespace], tab !== 'YAML')
  const summaries = useSveltosProfileList<SveltosClusterSummary>('clustersummaries', [namespace], tab === 'Profiles')
  const allProfiles = useMemo(() => [...(clusterProfiles.data?.items ?? []), ...(profiles.data?.items ?? [])],
    [clusterProfiles.data, profiles.data])
  const summaryCoverage = summaries.isError ? unknown : summaries.data?.coverage ?? unknown
  const index = useMemo(() => indexSveltosSummaries(summaries.data?.items ?? []), [summaries.data?.items])
  const targetedProfiles = useMemo(() => tab === 'Profiles' ? sveltosProfilesForCluster(target, allProfiles, index, summaryCoverage) : [],
    [target, allProfiles, index, summaryCoverage, tab])
  const targetKey = sveltosTargetKey(target)
  const unrecorded = useMemo(() => allProfiles
    .filter(profile => profile.kind === 'Profile' ? !profiles.isError : !clusterProfiles.isError)
    .filter(profile => !profile.status?.matchingClusters?.some(ref => sveltosTargetKey(ref) === targetKey))
    .sort((a, b) => a.metadata.name.localeCompare(b.metadata.name) || profileKey(a).localeCompare(profileKey(b))),
  [allProfiles, clusterProfiles.isError, profiles.isError, targetKey])
  const needle = query.trim().toLowerCase()
  const matches = needle ? unrecorded.filter(profile =>
    `${profile.metadata.namespace ?? ''}/${profile.metadata.name}`.toLowerCase().includes(needle)) : unrecorded
  const shownProfiles = matches.slice(0, shown)
  const inspected = targetedProfiles.find(row => profileKey(row.profile) === explainedKey)?.profile
  const relatedProfiles = targetedProfiles.map(row => row.profile)
    .filter(profile => profile.kind === 'Profile' ? !profiles.isError : !clusterProfiles.isError)
  const clusterSets = useSveltosSets(undefined, tab === 'Profiles' && (
    (inspected?.kind === 'ClusterProfile' && !!inspected.spec?.setRefs?.length) ||
    (whyOpen && shownProfiles.some(profile => profile.kind === 'ClusterProfile' && !!profile.spec?.setRefs?.length))
  ))
  const sets = useSveltosSets(namespace, tab === 'Profiles' && (
    (inspected?.kind === 'Profile' && !!inspected.spec?.setRefs?.length) ||
    (whyOpen && shownProfiles.some(profile => profile.kind === 'Profile' &&
      profile.metadata.namespace === namespace && !!profile.spec?.setRefs?.length))
  ))
  const explain = (profile: SveltosProfile, delivery?: SveltosTargetDelivery) =>
    explainSveltosTargeting(profile, target, {
      ...(profile.kind === 'Profile' ? sets : clusterSets),
      registration: resource.isError ? undefined : clusterResource,
      relatedProfiles,
      delivery,
    })
  const profileCoverage = profiles.error instanceof ApiError
    ? profiles.error.data?.coverage as ResourceCoverage | undefined : profiles.data?.coverage
  const namespaceGaps = profileCoverage?.status === 'partial' ? profileCoverage.gaps : []
  const unreadNamespaces = namespaceGaps.reduce((count, gap) => count + (gap.namespaces?.count ?? 0), 0)
  const bound = namespaceGaps.some(gap => gap.namespaces?.count === undefined) ? 'at least ' : ''
  const profileNotice = unreadNamespaces > 0 ? `Radar couldn’t read Profiles in ${bound}${pluralize(unreadNamespaces, 'namespace')}.`
    : resourceCoverageNotice(profileCoverage, 'Profiles') ?? resourceNarrowedNotice(profileCoverage)
  const checkingEvidence = (profile: SveltosProfile) => resource.isLoading || (
    !!profile.spec?.setRefs?.length && (profile.kind === 'ClusterProfile' ? clusterSets.isLoading : sets.isLoading)
  )
  const gaps = sveltosClusterReadGaps({
    clusterProfiles: clusterProfiles.isError ? unknown : clusterProfiles.data?.coverage ?? unknown,
    profiles: profiles.isError ? unknown : profiles.data?.coverage ?? unknown,
    summaries: summaryCoverage,
  }, namespace)
  const unread = [gaps.clusterProfiles && 'ClusterProfiles', gaps.profiles && `Profiles in ${namespace}`,
    gaps.summaries && `ClusterSummaries in ${namespace}`].filter(Boolean)
  const checkingProfiles = clusterProfiles.isLoading || profiles.isLoading

  const configurationOptions = resourceQueryOptions<SveltosClusterConfiguration>(
    'clusterconfigurations', namespace, sveltosClusterConfigurationName(target), SVELTOS_CONFIG_GROUP,
    { cacheScope, enabled: tab === 'Applied' },
  )
  const configuration = useQuery({
    ...configurationOptions,
    retry: (count, error) => !isNotFoundError(error) && !isForbiddenError(error) && configurationOptions.retry(count, error),
    refetchInterval: false,
  })
  const applied = configuration.data ? readSveltosAppliedGroups(configuration.data.resource) : []
  const readableProfiles = new Set(allProfiles.map(profile =>
    profilePath(profile.kind, profile.metadata.namespace ?? '', profile.metadata.name, target)))

  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-auto">
      <header className="space-y-4 border-b border-theme-border px-5 py-4">
        <PageHeader icon={Server} title={name} description={`Sveltos · ${capi ? 'Cluster API' : 'SveltosCluster'} · ${namespace}`} onBack={() => navigate(sveltosClustersLocation(searchParams))} />
        {!capi && resource.isLoading ? <PaneLoader label="Loading cluster registration…" /> : (
          <>
            {reason && <AlertBanner variant={disconnected ? 'error' : 'warning'}
              title={disconnected ? 'Sveltos reported a cluster connection problem' : 'Sveltos connection message'} message={reason} />}
            {!capi && !registration && <AlertBanner variant="warning" title="Could not read the cluster registration" message={resource.error?.message} />}
            <PropertyList>
              <Property label="Connection" value={<SveltosClusterConnectionBadges registration={registration} />} />
              <Property label="Kubernetes version" value={registration?.status?.version || 'Unknown'} />
              <Property label="Mode" value={<SveltosClusterMode registration={registration} />} />
            </PropertyList>
            <KeyValueBadgeList items={clusterResource?.metadata.labels} />
          </>
        )}
      </header>
      <nav aria-label="Cluster view" className="flex shrink-0 gap-4 border-b border-theme-border px-5">
        {tabs.map(name => (
          <button key={name} type="button" aria-pressed={tab === name} onClick={() => setTab(name)}
            className={`border-b-2 px-2 py-2.5 text-sm font-medium ${tab === name ? 'border-current text-theme-text-primary' : 'border-transparent text-theme-text-secondary hover:text-theme-text-primary'}`}>
            {name}
          </button>
        ))}
      </nav>
      <div className="min-w-0 space-y-4 p-5">
        {tab === 'Profiles' && (
          <>
            {!checkingProfiles && !summaries.isLoading && unread.length > 0 && (
              <p role="status" className="text-sm text-theme-text-secondary">
                Some profiles or delivery states may be missing. Radar couldn't read all {unread.join(', ')}.
              </p>
            )}
            {checkingProfiles && targetedProfiles.length === 0 ? <PaneLoader label="Loading profiles…" /> : targetedProfiles.length === 0 ? (
              <p className="text-sm text-theme-text-secondary">
                {gaps.clusterProfiles || gaps.profiles ? 'No readable profiles are known to target this cluster.' : 'No profiles target this cluster.'}
              </p>
            ) : (
              <ul className="divide-y divide-theme-border rounded-lg border border-theme-border bg-theme-surface">
                {targetedProfiles.map(({ profile, delivery }) => {
                  const { name, namespace = '' } = profile.metadata
                  const path = profilePath(profile.kind, namespace, name, target)
                  const reason = sveltosTargetReason(delivery, summaries.isLoading)
                  const key = profileKey(profile)
                  const open = explainedKey === key
                  const panelId = disclosurePanelId(targetPanelBase, key)
                  return (
                    <li key={key}>
                      <div className="flex flex-wrap items-center gap-x-3 gap-y-1 px-3 py-2 text-sm">
                        <button type="button" aria-expanded={open} aria-controls={panelId}
                          aria-label={`${open ? 'Hide' : 'Show'} targeting details for ${name}`}
                          onClick={() => setExplainedKey(open ? undefined : key)} className="rounded p-1 hover:bg-theme-hover">
                          <CollapseChevron open={open} className="h-4 w-4" />
                        </button>
                        <div className="min-w-0">
                          {path ? <Link to={path} className={linkClass}>{name}</Link> : name}
                          <div className="text-xs text-theme-text-tertiary">{profile.kind}{namespace && ` · ${namespace}`}</div>
                        </div>
                        <SveltosTargetBadge state={delivery.state} />
                        {reason && <p title={reason} className="min-w-0 flex-1 basis-44 truncate text-xs text-theme-text-secondary">{firstSveltosReasonLine(reason)}</p>}
                      </div>
                      <Collapse open={open} id={panelId} unmountOnExit>
                        <div className="px-3 pb-3 pl-12">
                          <RecordedTargetingEvidence loading={checkingEvidence(profile)} explain={() => explain(profile, delivery)} />
                        </div>
                      </Collapse>
                    </li>
                  )
                })}
              </ul>
            )}
            {!checkingProfiles && (unrecorded.length > 0 || profileNotice) && (
              <section className="space-y-2">
                <button {...whyDisclosure.buttonProps} type="button" onClick={() => setWhyOpen(open => !open)}
                  className="inline-flex items-center gap-1.5 text-sm font-medium text-theme-text-primary">
                  <CollapseChevron open={whyOpen} className="h-4 w-4" />
                  Not targeting this cluster · {unrecorded.length} readable
                </button>
                {profileNotice && <p className="text-xs text-theme-text-secondary">{profileNotice}</p>}
                <Collapse open={whyOpen} id={whyDisclosure.panelId} unmountOnExit>
                  <div className="space-y-2">
                    <p className="text-xs text-theme-text-secondary">Sveltos hasn’t recorded these profiles as targeting this cluster.</p>
                    {unrecorded.length > 0 && (
                      <input type="search" value={query} onChange={event => { setQuery(event.target.value); setShown(PAGE) }}
                        aria-label="Filter profiles by name or namespace" placeholder="Filter profiles…"
                        className="w-56 rounded border border-theme-border bg-theme-base px-2 py-1 text-xs text-theme-text-primary placeholder:text-theme-text-tertiary" />
                    )}
                    {matches.length > 0 ? (
                      <ul className="divide-y divide-theme-border rounded-lg border border-theme-border bg-theme-surface">
                        {shownProfiles.map(profile => (
                          <UnrecordedProfile key={profileKey(profile)} profile={profile} loading={checkingEvidence(profile)}
                            explain={() => explain(profile)} />
                        ))}
                      </ul>
                    ) : <p className="text-xs text-theme-text-secondary">{query ? 'No profiles match the filter.' : 'No readable profiles to explain.'}</p>}
                    {matches.length > shown && (
                      <button type="button" onClick={() => setShown(count => count + PAGE)} className={`${linkClass} text-xs`}>
                        Show {Math.min(PAGE, matches.length - shown)} more
                      </button>
                    )}
                  </div>
                </Collapse>
              </section>
            )}
          </>
        )}
        {tab === 'Applied' && (
          configuration.isLoading ? <PaneLoader label="Loading applied resources…" />
            : isNotFoundError(configuration.error) || (!configuration.error && !applied.length) ? (
              <p className="text-sm text-theme-text-secondary">Sveltos hasn't recorded anything applied to this cluster yet.</p>
            ) : isForbiddenError(configuration.error) ? (
              <AlertBanner variant="warning" title={`You can't read ClusterConfigurations in ${namespace}`} />
            ) : configuration.error ? (
              <AlertBanner variant="error" title="Could not read ClusterConfiguration" message={configuration.error instanceof Error ? configuration.error.message : undefined} />
            ) : (
              <div className="space-y-2">
                {applied.filter(group => group.resources.length || group.charts.length).map(group => {
                  const path = profilePath(group.kind, group.namespace, group.name, target)
                  return <AppliedProfile key={`${group.kind}/${group.namespace}/${group.name}`} group={group}
                    profileHref={readableProfiles.has(path) ? path : undefined} onOpenResource={onOpenResource} />
                })}
                {applied.some(group => !group.resources.length && !group.charts.length) && (
                  <p className="text-xs text-theme-text-secondary">
                    Nothing recorded as applied by {applied.filter(group => !group.resources.length && !group.charts.length).map(group => group.name).join(', ')}.
                    A dry run, a conflict or a failure leaves a profile here with nothing applied.
                  </p>
                )}
              </div>
            )
        )}
        {tab === 'YAML' && (
          resource.isLoading ? <PaneLoader label="Loading cluster YAML…" /> : clusterResource ? (
            <CodeViewer code={yaml.stringify(clusterResource, { lineWidth: 0 })} language="yaml" showLineNumbers />
          ) : (
            <AlertBanner variant="warning" title="Could not read the cluster YAML" message={resource.error?.message} />
          )
        )}
      </div>
    </div>
  )
}

function RecordedTargetingEvidence({ explain, loading }: {
  explain: () => ReturnType<typeof explainSveltosTargeting>
  loading: boolean
}) {
  return loading ? <PaneLoader label="Checking targeting evidence…" /> : <SveltosTargetingEvidence explanation={explain()} />
}

function UnrecordedProfile({ profile, explain, loading }: {
  profile: SveltosProfile
  explain: () => ReturnType<typeof explainSveltosTargeting>
  loading: boolean
}) {
  const [open, setOpen] = useState(false)
  const { buttonProps, panelId } = useDisclosure(open)
  const { name, namespace } = profile.metadata
  const explanation = loading ? undefined : explain()
  const reason = !explanation ? 'Checking targeting evidence…'
    : explanation.recorded === 'not-evaluated' ? 'Paused · targets not evaluated'
    : explanation.verdict === 'unknown' ? `Can’t tell · ${explanation.reason}`
    : explanation.disagreement ? `Radar finds a match · ${explanation.reason}` : explanation.reason
  return (
    <li>
      <button {...buttonProps} type="button" onClick={() => setOpen(value => !value)}
        aria-label={`${open ? 'Hide' : 'Show'} targeting details for ${namespace ? `${namespace}/` : ''}${name}`}
        className="flex w-full min-w-0 items-center gap-2 px-3 py-2 text-left hover:bg-theme-hover">
        <CollapseChevron open={open} className="h-4 w-4 shrink-0" />
        <span className="min-w-0 shrink-0 max-w-[45%] truncate text-sm text-theme-text-primary">{namespace && `${namespace}/`}{name}</span>
        <span title={reason} className="min-w-0 flex-1 truncate text-xs text-theme-text-secondary">{reason}</span>
      </button>
      <Collapse open={open} id={panelId} mountLazily>
        <div className="px-3 pb-3 pl-9">
          {explanation ? <SveltosTargetingEvidence explanation={explanation} /> : <PaneLoader label="Checking targeting evidence…" />}
        </div>
      </Collapse>
    </li>
  )
}

function AppliedProfile({ group, profileHref, onOpenResource }: {
  group: SveltosAppliedGroup
  profileHref?: string
  onOpenResource: (resource: SelectedResource) => void
}) {
  const [open, setOpen] = useState(false)
  const { panelId, buttonProps } = useDisclosure(open)
  return (
    <div className="rounded-lg border border-theme-border bg-theme-surface">
      <div className="flex items-center gap-2 px-3 py-2">
        <button {...buttonProps} type="button" onClick={() => setOpen(!open)}
          aria-label={`${open ? 'Hide' : 'Show'} applied items for ${group.name}`}
          className="rounded p-1 hover:bg-theme-hover">
          <CollapseChevron open={open} className="h-4 w-4" />
        </button>
        <div className="min-w-0 flex-1 text-sm font-medium text-theme-text-primary">
          {profileHref ? <Link to={profileHref} className={linkClass}>{group.name}</Link> : group.name}
          <div className="text-xs font-normal text-theme-text-secondary">{group.kind}{group.namespace && ` · ${group.namespace}`}</div>
        </div>
        <div className="text-right text-xs text-theme-text-secondary">
          {[group.charts.length > 0 && pluralize(group.charts.length, 'Helm release'), group.resources.length > 0 && pluralize(group.resources.length, 'object')].filter(Boolean).join(' · ')}
        </div>
      </div>
      <Collapse open={open} id={panelId} mountLazily>
        {group.resources.length === 0 && group.charts.length === 0 && (
          <p className="border-t border-theme-border px-3 py-2 text-sm text-theme-text-secondary">No applied objects or charts recorded for this profile.</p>
        )}
        <ul className="divide-y divide-theme-border border-t border-theme-border text-sm">
          {group.resources.map(({ group, kind, namespace = '', name, deploymentType, lastAppliedTime }, index) => {
            const resourceName = namespace ? `${namespace}/${name}` : name
            const local = deploymentType === 'Local'
            return (
              <li key={`${group}/${kind}/${resourceName}/${index}`} className="flex flex-wrap items-baseline gap-x-3 gap-y-1 px-3 py-2">
                <span className="text-xs text-theme-text-secondary">{kind}</span>
                {local ? (
                  <button type="button" className={linkClass}
                    onClick={() => onOpenResource({ kind: kindToPluralWithGroup(kind, group), namespace, name, group })}>
                    {resourceName}
                  </button>
                ) : <span className="break-all">{resourceName}</span>}
                {local && <span className="text-xs text-theme-text-secondary">On the management cluster</span>}
                <span className="ml-auto text-xs text-theme-text-secondary">Last applied <TimeValue timestamp={lastAppliedTime} fallback="unknown" /></span>
              </li>
            )
          })}
          {group.charts.map(chart => (
            <li key={`${chart.namespace}/${chart.releaseName}`} className="flex flex-wrap items-baseline gap-x-3 gap-y-1 px-3 py-2">
              <span className="text-xs text-theme-text-secondary">Helm</span>
              <span className="break-all">{chart.namespace && `${chart.namespace}/`}{chart.releaseName}</span>
              {chart.chartVersion && <span className="text-xs text-theme-text-secondary">Chart {chart.chartVersion}</span>}
              {chart.repoURL && <span className="break-all text-xs text-theme-text-secondary">{chart.repoURL}</span>}
              <span className="ml-auto text-xs text-theme-text-secondary">Last applied <TimeValue timestamp={chart.lastAppliedTime ?? undefined} fallback="unknown" /></span>
            </li>
          ))}
        </ul>
      </Collapse>
    </div>
  )
}
