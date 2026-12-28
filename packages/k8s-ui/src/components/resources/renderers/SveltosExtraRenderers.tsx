import { Filter, Server } from 'lucide-react'
import { LabelSelectorDisplay, Property, PropertyList, ResourceLink, Section } from '../../ui/drawer-components'
import type { ResourceRef } from '../../../types/core'
import { apiVersionToGroup } from '../../../utils/navigation'
import { SVELTOS_CLUSTER_GROUP } from '../../gitops/sveltos-display'
import { reportName, SVELTOS_CONFIG_GROUP } from '../resource-utils-sveltos'
import { Badge } from '../../ui/Badge'
import { SveltosList } from './SveltosList'

export function SveltosClusterSetRenderer({ data, onNavigate }: { data: any; onNavigate?: (ref: ResourceRef) => void }) {
  const { status, spec = {}, metadata } = data
  const namespace = metadata?.namespace
  const selected = status?.selectedClusterRefs
  const matching = status?.matchingClusterRefs
  return <>
    <ClusterList title="Selected clusters" refs={selected} namespace={namespace} onNavigate={onNavigate} />
    <Section title="Selection" icon={Filter}>
      <PropertyList>
        <Property label="Cluster selector" value={<LabelSelectorDisplay selector={spec.clusterSelector} emptyText="No label selector specified" />} />
        <Property label="Maximum replicas" value={spec.maxReplicas ?? 'Not specified'} />
      </PropertyList>
    </Section>
    {matching && <ClusterList title="Matching clusters" refs={matching} namespace={namespace} onNavigate={onNavigate} />}
    {spec.clusterRefs?.length > 0 && <ClusterList title="Explicit clusters" refs={spec.clusterRefs} namespace={namespace} onNavigate={onNavigate} />}
  </>
}

export function ReportLink({ owner, type, namespace, cluster, onNavigate }: {
  owner: { kind: string; name: string }
  type: string
  namespace: string
  cluster: string
  onNavigate?: (ref: ResourceRef) => void
}) {
  return <ResourceLink kind="ClusterReport" group={SVELTOS_CONFIG_GROUP} namespace={namespace}
    name={reportName(owner, type, cluster)} label="View dry run" onNavigate={onNavigate} />
}

export function ClusterList({ profile, title, refs, namespace, onNavigate, missing = 'Not reported' }: {
  profile?: any
  title: string
  refs?: { namespace?: string; kind?: string; name: string; apiVersion?: string }[]
  namespace?: string
  onNavigate?: (ref: ResourceRef) => void
  missing?: string
}) {
  return <Section title={refs ? `${title} (${refs.length})` : title} icon={Server}>
    {!refs?.length ? <p className="text-sm">{refs ? 'None' : missing}</p>
      : <SveltosList items={refs} placeholder="Search clusters" search={ref => [ref.namespace || namespace, ref.name].filter(Boolean).join('/')}>
        {page => <ul className="space-y-1 text-sm">
          {page.map((ref, i) => {
            const kind = ref.kind || 'SveltosCluster'
            const group = apiVersionToGroup(ref.apiVersion) || (kind === 'Cluster' ? 'cluster.x-k8s.io' : SVELTOS_CLUSTER_GROUP)
            const ns = ref.namespace || namespace
            return <li key={i} className="flex flex-wrap items-center gap-2">
              <Badge kind={kind}>{kind}</Badge>
              <ResourceLink kind={kind} group={group} name={ref.name} namespace={ns} label={[ns, ref.name].filter(Boolean).join('/')} onNavigate={onNavigate} />
              {profile && ns && <ReportLink owner={{ kind: profile.kind, name: profile.metadata.name }} type={kind === 'Cluster' ? 'Capi' : 'Sveltos'}
                namespace={ns} cluster={ref.name} onNavigate={onNavigate} />}
            </li>
          })}
        </ul>}
      </SveltosList>}
  </Section>
}
