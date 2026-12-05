import { useMemo, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { GitBranch } from 'lucide-react'
import yaml from 'yaml'
import {
  PageHeader, PaneLoader, gitOpsRouteForKind, gitOpsRouteForOwner, indexSveltosSummaries, kindToPluralWithGroup, readSveltosDelivery,
  SVELTOS_CONFIG_GROUP, SveltosTargetList, sveltosTargetParam, type SelectedResource, type SveltosClusterSummary,
} from '@skyhook-io/k8s-ui'
import { apiVersionToGroup } from '@skyhook-io/k8s-ui/utils/navigation'
import { isSveltosPaused } from '@skyhook-io/k8s-ui/components/gitops/sveltos'
import { SveltosProfileFacts, SveltosTargetLink } from '@skyhook-io/k8s-ui/components/resources/renderers/SveltosRenderers'
import { ManagedByChip } from '@skyhook-io/k8s-ui'
import { AlertBanner } from '@skyhook-io/k8s-ui/components/ui/drawer-components'
import type { ResourceRef } from '@skyhook-io/k8s-ui/types/core'
import { fetchResourceList, isUnretryableReadError, useRadarFeature } from '../../api/client'
import { useSveltosProfile } from '../../api/resourceActions'
import { createListRefetchInterval } from '../../api/resourceLists'
import { CodeViewer } from '../ui/CodeViewer'
import { SveltosProfilePause } from './SveltosProfilePause'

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
  const { support: pauseSupport } = useRadarFeature('sveltosProfilePause')
  const resource = useSveltosProfile(kind, namespace, name)
  const profile = resource.data?.resource
  const expectedKind = kind === 'clusterprofiles' ? 'ClusterProfile' : 'Profile'
  const valid = profile?.kind === expectedKind && apiVersionToGroup(profile.apiVersion) === SVELTOS_CONFIG_GROUP
  const summaryNamespaces = namespace ? [namespace] : namespaces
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
  const profileSummaries = profile?.metadata.uid ? index.get(profile.metadata.uid) : undefined
  const relationships = resource.data?.relationships
  const manager = relationships?.ownership?.manager
  const open = (ref: ResourceRef) => onOpenResource({
    kind: kindToPluralWithGroup(ref.kind, ref.group ?? ''), namespace: ref.namespace, name: ref.name, group: ref.group,
  })

  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-auto">
      <header className="space-y-4 border-b border-theme-border px-5 py-4">
        <PageHeader
          icon={GitBranch}
          title={name}
          description={['Sveltos', expectedKind, namespace].filter(Boolean).join(' · ')}
          onBack={() => navigate('/gitops')}
          actions={valid && pauseSupport === 'supported' ? (
            <SveltosProfilePause profile={profile} relationships={relationships} summaries={profileSummaries} />
          ) : undefined}
        />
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
                  renderTarget={ref => <SveltosTargetLink target={ref} onNavigate={open} />}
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
