import { useMemo, useState } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { GitBranch } from 'lucide-react'
import yaml from 'yaml'
import {
  PageHeader, PaneLoader, gitOpsRouteForKind, gitOpsRouteForOwner, indexSveltosConfigurations, indexSveltosReports, indexSveltosSummaries,
  kindToPluralWithGroup, readSveltosDelivery, SVELTOS_CONFIG_GROUP, SveltosPlanOverview, SveltosTargetEvidence, SveltosTargetList, sveltosTargetParam,
  type SelectedResource, type SveltosClusterConfiguration, type SveltosClusterReport, type SveltosClusterSummary, type SveltosProfile,
  type SveltosTargetEvidenceSources,
} from '@skyhook-io/k8s-ui'
import { apiVersionToGroup } from '@skyhook-io/k8s-ui/utils/navigation'
import { isSveltosClusterTarget, isSveltosPaused, namespaceWasRead, sveltosTargetKey, type SveltosClusterRef } from '@skyhook-io/k8s-ui/components/gitops/sveltos'
import { SveltosProfileFacts, SveltosTargetLink } from '@skyhook-io/k8s-ui/components/resources/renderers/SveltosRenderers'
import { ManagedByChip } from '@skyhook-io/k8s-ui'
import { AlertBanner } from '@skyhook-io/k8s-ui/components/ui/drawer-components'
import type { ResourceRef } from '@skyhook-io/k8s-ui/types/core'
import { fetchResourceList, isUnretryableReadError, useRadarFeature, useResource } from '../../api/client'
import { createListRefetchInterval, type ResourceListResult } from '../../api/resourceLists'
import { CodeViewer } from '../ui/CodeViewer'
import { sveltosClusterLocation } from './gitops-navigation'

const tabs = ['Clusters', 'Spec', 'YAML'] as const
const summaryRefetchInterval = createListRefetchInterval(120_000)

export function SveltosProfileDetail({ kind, namespace, name, namespaces, onOpenResource }: {
  kind: string
  namespace: string
  name: string
  namespaces: string[]
  onOpenResource: (resource: SelectedResource) => void
}) {
  const navigate = useNavigate()
  const [searchParams] = useSearchParams()
  const selectedTarget = searchParams.get('target') ?? undefined
  const [tab, setTab] = useState<(typeof tabs)[number]>('Clusters')
  const resource = useResource<SveltosProfile>(kind, namespace, name, SVELTOS_CONFIG_GROUP)
  const profile = resource.data
  const expectedKind = kind === 'clusterprofiles' ? 'ClusterProfile' : 'Profile'
  const valid = profile?.kind === expectedKind && apiVersionToGroup(profile.apiVersion) === SVELTOS_CONFIG_GROUP
  const pinnedNamespace = profile?.status?.matchingClusters?.find(ref => sveltosTargetParam(ref) === selectedTarget)?.namespace
  const summaryNamespaces = namespace ? [namespace]
    : pinnedNamespace && namespaces.length > 0 && !namespaces.includes(pinnedNamespace) ? [...namespaces, pinnedNamespace]
    : namespaces
  const summaries = useQuery({
    queryKey: ['resources', 'clustersummaries', 'sveltos-gitops', summaryNamespaces],
    queryFn: ({ signal }) => fetchResourceList<SveltosClusterSummary>('clustersummaries', {
      group: SVELTOS_CONFIG_GROUP, namespaces: summaryNamespaces, signal,
    }),
    enabled: valid,
    retry: (count, error) => !isUnretryableReadError(error) && count < 2,
    refetchInterval: summaryRefetchInterval,
  })
  const index = useMemo(() => indexSveltosSummaries(summaries.data?.items ?? []), [summaries.data?.items])
  const uid = profile?.metadata.uid
  const evidenceNamespaces = [...new Set([
    ...(profile?.status?.matchingClusters ?? []).map(target => target.namespace),
    ...(uid ? index.get(uid) ?? [] : []).map(summary => summary.spec?.clusterNamespace),
  ].filter((namespace): namespace is string => !!namespace))].sort()
  const hasTargets = evidenceNamespaces.length > 0
  const dryRun = profile?.spec?.syncMode === 'DryRun'
  const { support: reportSupport } = useRadarFeature('sveltosReportRedaction')
  const configurations = useQuery({
    queryKey: ['resources', 'clusterconfigurations', 'sveltos-gitops', evidenceNamespaces],
    queryFn: ({ signal }) => fetchResourceList<SveltosClusterConfiguration>('clusterconfigurations', {
      group: SVELTOS_CONFIG_GROUP, namespaces: evidenceNamespaces, signal,
    }),
    enabled: valid && hasTargets && !dryRun,
    retry: (count, error) => !isUnretryableReadError(error) && count < 2,
    refetchInterval: summaryRefetchInterval,
  })
  const reports = useQuery({
    queryKey: ['resources', 'clusterreports', 'sveltos-gitops', evidenceNamespaces],
    queryFn: ({ signal }) => fetchResourceList<SveltosClusterReport>('clusterreports', {
      group: SVELTOS_CONFIG_GROUP, namespaces: evidenceNamespaces, signal,
    }),
    enabled: valid && hasTargets && dryRun && reportSupport === 'supported',
    retry: (count, error) => !isUnretryableReadError(error) && count < 2,
    refetchInterval: summaryRefetchInterval,
  })
  const configurationIndex = useMemo(() => configurations.data && indexSveltosConfigurations(configurations.data.items), [configurations.data])
  const reportIndex = useMemo(() => reports.data && indexSveltosReports(reports.data.items), [reports.data])
  const ownedReports = uid ? reportIndex?.get(uid) : undefined
  const reportsForTarget = (target: SveltosClusterRef): SveltosTargetEvidenceSources['reports'] =>
    reportSupport === 'unsupported' ? { unavailable: 'this cluster runs a Radar that predates dry-run plans.' }
      : reportSupport === 'unknown' ? { loading: true }
      : sourceFor(reports, reportIndex, target, 'ClusterReports', ownedReports?.has(sveltosTargetKey(target)))
  const evidenceSources = (target: SveltosClusterRef): SveltosTargetEvidenceSources => ({
    configurations: sourceFor(configurations, configurationIndex, target, 'ClusterConfigurations', configurationIndex?.has(sveltosTargetKey(target))),
    reports: reportsForTarget(target),
  })
  const delivery = valid ? readSveltosDelivery(profile, index, summaries.data?.coverage) : undefined
  const manager = resource.relationships?.ownership?.manager
  const open = (ref: ResourceRef) => onOpenResource({
    kind: kindToPluralWithGroup(ref.kind, ref.group ?? ''), namespace: ref.namespace, name: ref.name, group: ref.group,
  })

  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-auto">
      <header className="space-y-4 border-b border-theme-border px-5 py-4">
        <PageHeader icon={GitBranch} title={name} description={['Sveltos', expectedKind, namespace].filter(Boolean).join(' · ')} onBack={() => navigate('/gitops')} />
        {valid && (
          <>
            {manager && <ManagedByChip manager={manager} onOpen={owner => navigate(gitOpsRouteForOwner(owner))} />}
            <SveltosProfileFacts profile={profile} onNavigate={open} />
          </>
        )}
      </header>
      {resource.isLoading ? <PaneLoader label="Loading profile…" className="flex-1" /> : !valid || !delivery ? (
        <div className="p-5"><AlertBanner variant="error" title="Could not read the Sveltos profile" message={resource.error?.message} /></div>
      ) : (
        <>
          <nav aria-label="Profile view" className="flex shrink-0 gap-4 border-b border-theme-border px-5">
            {tabs.map(name => (
              <button key={name} type="button" aria-pressed={tab === name} onClick={() => setTab(name)}
                className={`border-b-2 px-2 py-2.5 text-sm font-medium ${tab === name ? 'border-current text-theme-text-primary' : 'border-transparent text-theme-text-secondary hover:text-theme-text-primary'}`}>
                {name}
              </button>
            ))}
          </nav>
          <div className="min-w-0 space-y-4 p-5">
            {tab === 'Spec' && <CodeViewer code={yaml.stringify(profile.spec ?? {}, { lineWidth: 0 })} language="yaml" showLineNumbers />}
            {tab === 'YAML' && <CodeViewer code={yaml.stringify(profile, { lineWidth: 0 })} language="yaml" showLineNumbers />}
            {tab === 'Clusters' && (
              <>
                <p className="text-sm font-medium text-theme-text-primary">{delivery.label}</p>
                {summaries.error && <AlertBanner variant="warning" title="Could not read ClusterSummaries" message={summaries.error.message} />}
                <SveltosPlanOverview profile={profile} targets={delivery.rows.filter(row => row.state !== 'cleanup')} reportsForTarget={reportsForTarget} />
                <SveltosTargetList
                  delivery={delivery}
                  paused={isSveltosPaused(profile)}
                  loading={summaries.isLoading}
                  renderTarget={ref => isSveltosClusterTarget(ref) ? (
                    <Link className="text-accent-text hover:underline" to={sveltosClusterLocation(ref, searchParams)}>{ref.namespace}/{ref.name}</Link>
                  ) : <SveltosTargetLink target={ref} onNavigate={open} />}
                  renderTargetEvidence={(target, summary) => (
                    <SveltosTargetEvidence profile={profile} target={target} summary={summary} sources={evidenceSources(target)} />
                  )}
                  selected={selectedTarget}
                  dependsOn={profile.spec?.dependsOn}
                  onOpenDependency={(dependency, target) => {
                    const route = gitOpsRouteForKind(expectedKind, namespace, dependency, SVELTOS_CONFIG_GROUP)
                    if (route) navigate(`${route}&target=${encodeURIComponent(sveltosTargetParam(target))}`)
                  }}
                />
              </>
            )}
          </div>
        </>
      )}
    </div>
  )
}

// A list read can cover some namespaces and not others, so whether a
// target's record is missing or unread is decided per target.
function sourceFor<T>(
  query: { data?: ResourceListResult<unknown>; isLoading: boolean; error: Error | null },
  index: T | undefined,
  target: SveltosClusterRef,
  plural: string,
  found: boolean | undefined,
): { index?: T; loading?: boolean; unavailable?: string } {
  if (found) return { index }
  if (query.isLoading) return { loading: true }
  if (query.error) return { unavailable: query.error.message }
  if (!namespaceWasRead(query.data?.coverage, target.namespace)) return { unavailable: `Radar couldn't verify ${plural} in ${target.namespace}.` }
  return { index }
}
