import { useMemo, useState } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { Server } from 'lucide-react'
import yaml from 'yaml'
import {
  PageHeader, PaneLoader, SVELTOS_CONFIG_GROUP, SveltosClusterConnectionBadges, SveltosClusterMode, SveltosTargetBadge,
  firstSveltosReasonLine, gitOpsRouteForKind, indexSveltosSummaries, kindToPluralWithGroup, readSveltosAppliedGroups,
  sveltosClusterConfigurationName, sveltosClusterConnection, sveltosClusterReadGaps, sveltosProfilesForCluster,
  sveltosTargetParam, sveltosTargetReason,
  type ResourceCoverage, type SelectedResource, type SveltosAppliedGroup, type SveltosCluster,
  type SveltosClusterConfiguration, type SveltosClusterRef, type SveltosClusterSummary, type SveltosProfile,
} from '@skyhook-io/k8s-ui'
import { Collapse, CollapseChevron, useDisclosure } from '@skyhook-io/k8s-ui/components/ui/Collapse'
import { TimeValue } from '@skyhook-io/k8s-ui/components/ui/ScheduleValue'
import { AlertBanner, KeyValueBadgeList, Property, PropertyList } from '@skyhook-io/k8s-ui/components/ui/drawer-components'
import { apiVersionToGroup } from '@skyhook-io/k8s-ui/utils/navigation'
import { pluralize } from '@skyhook-io/k8s-ui/utils/pluralize'
import {
  fetchResourceList, isForbiddenError, isKindSyncFailed, isNotFoundError, isStillLoadingError, isUnretryableReadError,
  resourceQueryOptions, useResource,
} from '../../api/client'
import { getApiBase } from '../../api/config'
import { createListRefetchInterval } from '../../api/resourceLists'
import { CodeViewer } from '../ui/CodeViewer'
import { sveltosClustersLocation } from './gitops-navigation'

const tabs = ['Profiles', 'Applied', 'YAML'] as const
const linkClass = 'text-accent-text hover:underline'
const unknown: ResourceCoverage = { status: 'unknown' }
type ClusterResource = SveltosCluster | { apiVersion: string; kind: 'Cluster'; metadata: SveltosCluster['metadata'] }

function useClusterProfileList<T>(kind: string, namespaces: string[], enabled: boolean) {
  const refetchInterval = useMemo(() => createListRefetchInterval(120_000), [])
  return useQuery({
    queryKey: ['resources', kind, 'sveltos-cluster-detail', namespaces, getApiBase()],
    queryFn: ({ signal }) => fetchResourceList<T>(kind, { group: SVELTOS_CONFIG_GROUP, namespaces, summary: true, signal }),
    enabled,
    retry: (count, error) => isStillLoadingError(error) ||
      (!isKindSyncFailed(error) && !isNotFoundError(error) && !isForbiddenError(error) && !isUnretryableReadError(error) && count < 2),
    retryDelay: (count, error) => isStillLoadingError(error) ? 2000 : Math.min(1000 * 2 ** count, 30_000),
    refetchInterval,
  })
}

function profilePath(kind: string, namespace: string, name: string, target: SveltosClusterRef) {
  const path = gitOpsRouteForKind(kind, namespace, name, SVELTOS_CONFIG_GROUP)
  return path ? `${path}&target=${encodeURIComponent(sveltosTargetParam(target))}` : undefined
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
  const cacheScope = getApiBase()
  const resource = useResource<ClusterResource>(capi ? 'clusters' : 'sveltosclusters', namespace, name, apiVersionToGroup(target.apiVersion), {
    enabled: !capi || tab === 'YAML', cacheScope,
  })
  const clusterResource = resource.data?.kind === target.kind && apiVersionToGroup(resource.data.apiVersion) === apiVersionToGroup(target.apiVersion)
    ? resource.data : undefined
  const registration = clusterResource?.kind === 'SveltosCluster' ? clusterResource : undefined
  const { disconnected, reason } = sveltosClusterConnection(registration)
  const clusterProfiles = useClusterProfileList<SveltosProfile>('clusterprofiles', [], tab !== 'YAML')
  const profiles = useClusterProfileList<SveltosProfile>('profiles', [namespace], tab !== 'YAML')
  const summaries = useClusterProfileList<SveltosClusterSummary>('clustersummaries', [namespace], tab === 'Profiles')
  const allProfiles = [...(clusterProfiles.data?.items ?? []), ...(profiles.data?.items ?? [])]
  const summaryCoverage = summaries.isError ? unknown : summaries.data?.coverage ?? unknown
  const index = useMemo(() => indexSveltosSummaries(summaries.data?.items ?? []), [summaries.data?.items])
  const targetedProfiles = tab === 'Profiles' ? sveltosProfilesForCluster(target, allProfiles, index, summaryCoverage) : []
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
                  return (
                    <li key={`${profile.kind}/${namespace}/${name}`} className="flex flex-wrap items-center gap-x-3 gap-y-1 px-3 py-2 text-sm">
                      <div className="min-w-0">
                        {path ? <Link to={path} className={linkClass}>{name}</Link> : name}
                        <div className="text-xs text-theme-text-tertiary">{profile.kind}{namespace && ` · ${namespace}`}</div>
                      </div>
                      <SveltosTargetBadge state={delivery.state} />
                      {reason && <p title={reason} className="min-w-0 flex-1 basis-44 truncate text-xs text-theme-text-secondary">{firstSveltosReasonLine(reason)}</p>}
                    </li>
                  )
                })}
              </ul>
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
