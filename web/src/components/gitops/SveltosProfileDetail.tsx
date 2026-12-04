import { useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { GitBranch } from 'lucide-react'
import yaml from 'yaml'
import {
  Badge, PageHeader, PaneLoader, gitOpsRouteForOwner, indexSveltosSummaries, kindToPluralWithGroup, readSveltosDelivery,
  SVELTOS_CONFIG_GROUP, type SelectedResource, type SveltosClusterSummary, type SveltosProfile,
} from '@skyhook-io/k8s-ui'
import { apiVersionToGroup } from '@skyhook-io/k8s-ui/utils/navigation'
import { isSveltosPaused, sveltosTargetKey } from '@skyhook-io/k8s-ui/components/gitops/sveltos'
import { SveltosProfileFacts, SveltosSummaryFacts, SveltosTargetLink } from '@skyhook-io/k8s-ui/components/resources/renderers/SveltosRenderers'
import { ManagedByChip } from '@skyhook-io/k8s-ui'
import { AlertBanner } from '@skyhook-io/k8s-ui/components/ui/drawer-components'
import type { ResourceRef } from '@skyhook-io/k8s-ui/types/core'
import { fetchResourceList, isUnretryableReadError, useResource } from '../../api/client'
import { createListRefetchInterval } from '../../api/resourceLists'
import { CodeViewer } from '../ui/CodeViewer'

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
  const [tab, setTab] = useState<(typeof tabs)[number]>('Clusters')
  const resource = useResource<SveltosProfile>(kind, namespace, name, SVELTOS_CONFIG_GROUP)
  const profile = resource.data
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
                {delivery.rows.length > 0 && (
                  <ul className="divide-y divide-theme-border rounded-lg border border-theme-border">
                    {delivery.rows.map(row => (
                      <li key={sveltosTargetKey(row.ref)} className="space-y-2.5 p-3">
                        <div className="flex flex-wrap items-center gap-2 text-sm font-medium text-theme-text-primary">
                          <SveltosTargetLink target={row.ref} onNavigate={open} />
                          {!row.summary && isSveltosPaused(profile) && <Badge severity="warning">Paused</Badge>}
                        </div>
                        {row.profileFailure && <AlertBanner variant="error" title="Profile reconciliation failed for this cluster" message={row.profileFailure} />}
                        {row.summary ? (
                          <SveltosSummaryFacts summary={row.summary} features={row.features} paused={isSveltosPaused(profile)} />
                        ) : (
                          <p className="text-xs text-theme-text-secondary">
                            {summaries.isLoading ? 'Checking for a ClusterSummary…'
                              : row.absence === 'not-started' ? 'Not started · no ClusterSummary found'
                              : row.absence === 'paused' ? 'Paused · no ClusterSummary found'
                              : 'Unknown · Radar could not verify whether this namespace has a ClusterSummary'}
                          </p>
                        )}
                      </li>
                    ))}
                  </ul>
                )}
                {delivery.cleanup.length > 0 && (
                  <section className="space-y-2">
                    <h2 className="text-sm font-medium text-theme-text-primary">Cleanup</h2>
                    <ul className="divide-y divide-theme-border rounded-lg border border-theme-border">
                      {delivery.cleanup.map(({ ref, summary, unmatched }) => (
                        <li key={summary.metadata.uid ?? summary.metadata.name} className="space-y-2.5 p-3">
                          <div className="flex flex-wrap items-center gap-2 text-sm font-medium text-theme-text-primary">
                            <SveltosTargetLink target={ref} onNavigate={open} />
                            {unmatched && <Badge severity="neutral">No longer matched</Badge>}
                            {summary.metadata.deletionTimestamp && <Badge severity="warning">Terminating</Badge>}
                          </div>
                          <SveltosSummaryFacts summary={summary} paused={isSveltosPaused(profile)} />
                        </li>
                      ))}
                    </ul>
                  </section>
                )}
              </>
            )}
          </div>
        </>
      )}
    </div>
  )
}
