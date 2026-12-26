import { Layers, Server, Settings2 } from 'lucide-react'
import type { ResourceRef } from '../../../types/core'
import type { SveltosResourceFacts } from '../../../types/sveltos'
import { SveltosTargetDiagnostics } from '../../gitops/SveltosTargetDiagnostics'
import { SVELTOS_CLUSTER_GROUP } from '../../gitops/sveltos-display'
import { LabelSelectorDisplay, Property, PropertyList, ResourceLink, Section } from '../../ui/drawer-components'
import { TimeValue } from '../../ui/ScheduleValue'
import { dryRun, SVELTOS_CONFIG_GROUP, summaryOwner, syncModeLabel } from '../resource-utils-sveltos'
import { ReportLink, ClusterList, SveltosClusterSetRenderer } from './SveltosExtraRenderers'
import { ReportRows } from './SveltosReport'

interface SveltosProps {
  data: any
  onNavigate?: (ref: ResourceRef) => void
}

export function SveltosRenderer({ data, facts, onNavigate }: SveltosProps & { facts?: SveltosResourceFacts }) {
  if (data.kind === 'Set' || data.kind === 'ClusterSet') return <SveltosClusterSetRenderer data={data} onNavigate={onNavigate} />
  const report = data.kind === 'ClusterReport'
  const { spec = {}, status = {}, metadata } = data
  if (report || (facts && data.kind === 'ClusterSummary')) {
    const owner = summaryOwner(data)
    const type = report ? metadata.labels?.['projectsveltos.io/cluster-type'] : spec.clusterType
    const clusterKind = type === 'Sveltos' ? 'SveltosCluster' : type === 'Capi' ? 'Cluster' : undefined
    const target = [spec.clusterNamespace, spec.clusterName].filter(Boolean).join('/')
    return <>
      <Section title={report ? "Dry run" : "Delivery"} icon={Layers}>
        <PropertyList>
          <Property label="Profile" value={owner ? <ResourceLink kind={owner.kind} name={owner.name} namespace={owner.kind === 'Profile' ? metadata.namespace : ''} group={SVELTOS_CONFIG_GROUP} label={`${owner.kind} ${owner.name}`} onNavigate={onNavigate} /> : 'Not reported'} />
          <Property label="Cluster" value={clusterKind && spec.clusterNamespace && spec.clusterName
            ? <ResourceLink kind={clusterKind} group={clusterKind === 'Cluster' ? 'cluster.x-k8s.io' : SVELTOS_CLUSTER_GROUP} namespace={spec.clusterNamespace} name={spec.clusterName} label={target} onNavigate={onNavigate} />
            : target || 'Not reported'} />
          {report ? <Property label="Result" value={dryRun(data).result} /> : <>
            <Property label="Sync mode" value={syncModeLabel(spec.clusterProfileSpec?.syncMode)} />
            {facts?.paused && <Property label="Reconciliation" value="Paused · showing recorded results" />}
            {status.suspensionReason && <Property label="Reason" value={status.suspensionReason} />}
            {status.failureMessage && <Property label="Failure" value={status.failureMessage} />}
            {facts?.dependencies && <Property label="Dependencies" value={facts.dependencies} />}
            {owner && clusterKind && spec.clusterNamespace && spec.clusterName && spec.clusterProfileSpec?.syncMode === 'DryRun' &&
              <Property label="Report" value={<ReportLink owner={owner} type={type} namespace={spec.clusterNamespace} cluster={spec.clusterName} onNavigate={onNavigate} />} />}
          </>}
        </PropertyList>
      </Section>
      {report ? <ReportRows key={metadata.uid ?? `${metadata.namespace}/${metadata.name}`} data={data} /> : facts && <SveltosTargetDiagnostics data={data} facts={facts} />}
    </>
  }
  if (!facts) return null
  if (data.kind === 'SveltosCluster') {
    return <Section title="Cluster registration" icon={Server}>
      <PropertyList>
        {status.ready != null && <Property label="Ready" value={status.ready ? 'Yes' : 'No'} />}
        {status.connectionStatus && <Property label="Controller status" value={status.connectionStatus} />}
        {status.failureMessage && <Property label="Last failure" value={status.failureMessage} />}
        <Property label="Kubernetes version" value={status.version || 'Not reported'} />
        <Property label="Mode" value={spec.pullMode ? 'Pull' : 'Push'} />
        <Property label="Paused" value={spec.paused ? 'Yes' : 'No'} />
        {spec.workloadIdentity && <Property label="Authentication" value="Workload identity" />}
        {facts.kubeconfigSecret && <Property label="Kubeconfig Secret" value={<ResourceLink kind="Secret" namespace={metadata.namespace} name={facts.kubeconfigSecret} onNavigate={onNavigate} />} />}
        {spec.pullMode && <Property label="Last agent report" value={<TimeValue timestamp={status.agentLastReportTime} fallback="Not reported" />} />}
      </PropertyList>
    </Section>
  }
  const setKind = data.kind === 'Profile' ? 'Set' : 'ClusterSet'
  const sources: [string, Record<string, string>[]][] = [
    ['Policies', spec.policyRefs], ['Helm charts', spec.helmCharts],
    ['Kustomize', spec.kustomizationRefs], ['Templates', spec.templateResourceRefs?.map((ref: any) => ref.resource)],
  ]
  const configured = sources.filter(([, refs]) => refs?.length)
  return <>
    <Section title="Reconciliation" icon={Settings2}>
      <PropertyList>
        <Property label="State" value={facts.state} />
        {status.suspensionReason && <Property label="Reason" value={status.suspensionReason} />}
        <Property label="Sync mode" value={syncModeLabel(spec.syncMode)} />
        {!configured.length && <Property label="Sources" value="No sources configured" />}
        {configured.map(([label, refs]) => <Property key={label} label={`${label} (${refs.length})`} value={
          <ul>{refs.map((ref, i) => <li key={i}>
            {ref.chartName
              ? <>{ref.chartName} {ref.chartVersion} → release {[ref.releaseNamespace, ref.releaseName].filter(Boolean).join('/')}</>
              : [ref.kind, [ref.namespace, ref.name].filter(Boolean).join('/')].filter(Boolean).join(' ') || 'Name not reported'}
          </li>)}</ul>
        } />)}
        {spec.setRefs?.length > 0 && <Property label={setKind === 'Set' ? 'Sets' : 'Cluster sets'} value={
          <ul>{spec.setRefs.map((name: string) => <li key={name}>
            <ResourceLink kind={setKind} name={name} namespace={setKind === 'Set' ? metadata.namespace : ''} group={SVELTOS_CLUSTER_GROUP} onNavigate={onNavigate} />
          </li>)}</ul>
        } />}
        <Property label="Cluster selector" value={<LabelSelectorDisplay selector={spec.clusterSelector} emptyText="No label selector specified" />} />
      </PropertyList>
    </Section>
    {spec.clusterRefs?.length > 0 && <ClusterList title="Explicit clusters" refs={spec.clusterRefs} namespace={metadata.namespace} onNavigate={onNavigate} />}
    <ClusterList title="Matching clusters" refs={status.matchingClusters} profile={spec.syncMode === 'DryRun' ? data : undefined} namespace={metadata.namespace} onNavigate={onNavigate}
      missing={status.reconciliationSuspended || facts.state === 'Pause requested' ? 'Not evaluated while paused or suspended' : 'Sveltos may have found no matches or may still need to evaluate the profile.'} />
  </>
}
