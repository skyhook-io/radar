import { useMemo, useState } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { GitBranch } from 'lucide-react'
import yaml from 'yaml'
import {
  PageHeader, PaneLoader, gitOpsRouteForKind, gitOpsRouteForOwner, indexSveltosSummaries, kindToPluralWithGroup, readSveltosDelivery,
  SVELTOS_CLUSTER_GROUP, SVELTOS_CONFIG_GROUP, SveltosTargetList, sveltosTargetParam,
  type SelectedResource, type SveltosCluster, type SveltosClusterSummary, type SveltosProfile,
} from '@skyhook-io/k8s-ui'
import { apiVersionToGroup } from '@skyhook-io/k8s-ui/utils/navigation'
import { resourceCoverageNotice, resourceNarrowedNotice } from '@skyhook-io/k8s-ui/utils/resource-coverage'
import { isSveltosClusterTarget, isSveltosPaused, sveltosTargetKey } from '@skyhook-io/k8s-ui/components/gitops/sveltos'
import { explainSveltosTargeting } from '@skyhook-io/k8s-ui/components/gitops/sveltos-why'
import { SveltosProfileFacts, SveltosTargetLink } from '@skyhook-io/k8s-ui/components/resources/renderers/SveltosRenderers'
import { ManagedByChip } from '@skyhook-io/k8s-ui'
import { AlertBanner } from '@skyhook-io/k8s-ui/components/ui/drawer-components'
import { Collapse, CollapseChevron, useDisclosure } from '@skyhook-io/k8s-ui/components/ui/Collapse'
import type { ResourceRef } from '@skyhook-io/k8s-ui/types/core'
import { fetchResourceList, isUnretryableReadError, useResource, useResources } from '../../api/client'
import { getApiBase } from '../../api/config'
import { createListRefetchInterval } from '../../api/resourceLists'
import { CodeViewer } from '../ui/CodeViewer'
import { sveltosClusterLocation } from './gitops-navigation'
import { SveltosTargetingEvidence, useSveltosProfileList, useSveltosSets } from './SveltosTargeting'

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
                <SveltosTargetList
                  delivery={delivery}
                  paused={isSveltosPaused(profile)}
                  loading={summaries.isLoading}
                  renderTarget={ref => isSveltosClusterTarget(ref) ? (
                    <Link className="text-accent-text hover:underline" to={sveltosClusterLocation(ref, searchParams)}>{ref.namespace}/{ref.name}</Link>
                  ) : <SveltosTargetLink target={ref} onNavigate={open} />}
                  selected={selectedTarget}
                  dependsOn={profile.spec?.dependsOn}
                  onOpenDependency={(dependency, target) => {
                    const route = gitOpsRouteForKind(expectedKind, namespace, dependency, SVELTOS_CONFIG_GROUP)
                    if (route) navigate(`${route}&target=${encodeURIComponent(sveltosTargetParam(target))}`)
                  }}
                />
                {!resource.isError && <WhyCluster profile={profile} />}
              </>
            )}
          </div>
        </>
      )}
    </div>
  )
}

function WhyCluster({ profile }: { profile: SveltosProfile }) {
  const [open, setOpen] = useState(false)
  const { buttonProps, panelId } = useDisclosure(open)
  const [selected, setSelected] = useState('')
  const [filter, setFilter] = useState('')
  const registrations = useResources<SveltosCluster>('sveltosclusters', undefined, SVELTOS_CLUSTER_GROUP, {
    enabled: open, cacheScope: getApiBase(),
  })
  const candidates = useMemo(() => {
    const recorded = new Set(profile.status?.matchingClusters?.map(sveltosTargetKey))
    if (registrations.isError) return []
    return (registrations.data ?? []).flatMap(registration => {
      const { namespace, name } = registration.metadata
      if (!namespace) return []
      const ref = { kind: registration.kind, apiVersion: registration.apiVersion, namespace, name }
      const key = sveltosTargetKey(ref)
      if (!isSveltosClusterTarget(ref) || ref.kind !== 'SveltosCluster' || recorded.has(key)) return []
      return [{ label: `${namespace}/${name}`, ref, key, registration }]
    }).sort((a, b) => a.label.localeCompare(b.label))
  }, [profile.status?.matchingClusters, registrations.data, registrations.isError])
  const candidate = candidates.find(cluster => cluster.key === selected)
  const namespace = profile.kind === 'Profile' ? profile.metadata.namespace : undefined
  const setEvidence = useSveltosSets(namespace, open && !!candidate &&
    (namespace === undefined || candidate.ref.namespace === namespace) && !!profile.spec?.setRefs?.length)
  const relatedProfiles = useSveltosProfileList<SveltosProfile>(
    profile.kind === 'Profile' ? 'profiles' : 'clusterprofiles', namespace ? [namespace] : [],
    open && !!candidate && (namespace === undefined || candidate.ref.namespace === namespace),
  )
  const explanation = candidate && explainSveltosTargeting(profile, candidate.ref, {
    ...setEvidence, registration: candidate.registration,
    relatedProfiles: relatedProfiles.isError ? undefined : relatedProfiles.data?.items,
  })
  const matches = candidates.filter(cluster => cluster.label.toLowerCase().includes(filter.trim().toLowerCase()))
  const options = candidate ? [candidate, ...matches.filter(cluster => cluster.key !== selected).slice(0, 49)] : matches.slice(0, 50)
  const coverage = registrations.coverage
  const coverageNotice = resourceCoverageNotice(coverage, 'cluster registrations') ?? resourceNarrowedNotice(coverage)

  return (
    <section className="space-y-2">
      <button {...buttonProps} type="button" onClick={() => setOpen(value => !value)}
        className="inline-flex items-center gap-1.5 text-sm font-medium text-theme-text-primary">
        <CollapseChevron open={open} className="h-4 w-4" />
        Why isn’t a cluster targeted?
      </button>
      <Collapse open={open} id={panelId} unmountOnExit>
        <div className="space-y-2">
          {registrations.isLoading ? <PaneLoader label="Loading cluster registrations…" /> : registrations.isError ? (
            <p role="status" className="text-xs text-theme-text-secondary">Radar couldn’t read cluster registrations.</p>
          ) : (
            <>
              {coverageNotice && <p role="status" className="text-xs text-theme-text-secondary">{coverageNotice}</p>}
              {candidates.length === 0 ? (
                <p className="text-xs text-theme-text-secondary">No readable cluster registrations outside Sveltos’ recorded targets.</p>
              ) : (
                <div className="flex flex-wrap items-center gap-2">
                  {candidates.length > 50 && (
                    <input type="search" aria-label="Filter cluster registrations" placeholder="Filter clusters…" value={filter}
                      onChange={event => setFilter(event.target.value)}
                      className="w-48 rounded border border-theme-border bg-theme-base px-2 py-1 text-xs text-theme-text-primary placeholder:text-theme-text-tertiary" />
                  )}
                  <select aria-label="Cluster to explain" value={candidate?.key ?? ''} onChange={event => setSelected(event.target.value)}
                    className="max-w-full rounded border border-theme-border bg-theme-base px-2 py-1 text-xs text-theme-text-primary">
                    <option value="">Choose a cluster</option>
                    {options.map(({ key, label }) => <option key={key} value={key}>{label}</option>)}
                  </select>
                  {matches.length > 50 && <span className="text-xs text-theme-text-secondary">Filter to find more clusters.</span>}
                  {matches.length === 0 && <span className="text-xs text-theme-text-secondary">No clusters match the filter.</span>}
                </div>
              )}
              {setEvidence.isLoading || relatedProfiles.isLoading ? <PaneLoader label="Checking targeting evidence…" />
                : explanation && <SveltosTargetingEvidence explanation={explanation} />}
            </>
          )}
        </div>
      </Collapse>
    </section>
  )
}
