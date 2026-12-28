import { useState } from 'react'
import { Badge } from '../../ui/Badge'
import { Disclosure } from '../../ui/Disclosure'
import { CirclePlay, Layers, Server, Settings2 } from 'lucide-react'
import type { ResourceRef } from '../../../types/core'
import type { SveltosMatch, SveltosResourceFacts } from '../../../types/sveltos'
import { SveltosResume } from '../../gitops/SveltosResume'
import { SveltosTargetDiagnostics } from '../../gitops/SveltosTargetDiagnostics'
import { HEALTH_BADGE_COLORS } from '../../../utils/badge-colors'
import { SVELTOS_CLUSTER_GROUP, sveltosLevel } from '../../gitops/sveltos-display'
import { LabelSelectorDisplay, Property, PropertyList, ResourceLink, Section } from '../../ui/drawer-components'
import { TimeValue } from '../../ui/ScheduleValue'
import { managedClusterPaused, dryRun, SVELTOS_CONFIG_GROUP, summaryOwner, syncModeLabel } from '../resource-utils-sveltos'
import { ClassifierDetails, ClusterLabels, SetDetails } from './SveltosClassification'
import { ReportLink, ClusterList } from './SveltosExtraRenderers'
import { Configuration, Installed, installationWarning, installations, type Inventory } from './SveltosInstalled'
import { ReportRows } from './SveltosReport'

export interface SveltosProps {
  active?: boolean
  inventory?: Inventory
  facts?: SveltosResourceFacts
  data: any
  onNavigate?: (ref: ResourceRef) => void
}

export function SveltosRenderer({ data, facts, onNavigate, inventory }: SveltosProps) {
  if (data.kind === 'ClusterConfiguration') return <Configuration data={data} onNavigate={onNavigate} />
  if (data.kind === 'Set' || data.kind === 'ClusterSet') return <SetDetails data={data} facts={facts} onNavigate={onNavigate} />
  if (data.kind === 'Classifier' || data.kind === 'ManagementClusterClassifier') return <ClassifierDetails data={data} facts={facts} onNavigate={onNavigate} />
  const report = data.kind === 'ClusterReport'
  const { spec = {}, status = {}, metadata } = data
  if (report || (facts && data.kind === 'ClusterSummary')) {
    const owner = summaryOwner(data)
    const entry = inventory?.entries?.[0]
    const dry = spec.clusterProfileSpec?.syncMode === 'DryRun'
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
            {owner && clusterKind && spec.clusterNamespace && spec.clusterName && dry &&
              <Property label="Report" value={<ReportLink owner={owner} type={type} namespace={spec.clusterNamespace} cluster={spec.clusterName} onNavigate={onNavigate} />} />}
          </>}
        </PropertyList>
      </Section>
      {report ? <ReportRows key={metadata.uid ?? `${metadata.namespace}/${metadata.name}`} data={data} /> : facts && <SveltosTargetDiagnostics data={data} facts={facts} />}
      {inventory && <Section title="Installed by Sveltos" icon={Layers}>
        {entry ? <Installed expanded entry={entry} state={facts?.state} dry={dry} onNavigate={onNavigate} />
          : <p className="text-sm">{inventory.notice || installationWarning(facts?.state, dry, true)}</p>}
      </Section>}
    </>
  }
  if (!facts) return null
  if (data.kind === 'Cluster') return <>
    <ClusterLabels data={data} facts={facts} onNavigate={onNavigate} />
    {facts.results && <Results key={metadata.uid ?? `${metadata.namespace}/${metadata.name}`} data={data} state={facts.state} inventory={inventory} results={facts.results} onNavigate={onNavigate} />}
  </>
  if (data.kind === 'SveltosCluster') {
    return <>
      <Section title="Cluster registration" icon={Server}>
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
      <ClusterLabels data={data} facts={facts} onNavigate={onNavigate} />
      {facts.results && <Results key={metadata.uid ?? `${metadata.namespace}/${metadata.name}`} data={data} state={facts.state} inventory={inventory} results={facts.results} onNavigate={onNavigate} />}
    </>
  }
  const setKind = data.kind === 'Profile' ? 'Set' : 'ClusterSet'
  const sources: [string, Record<string, string>[]][] = [
    ['Policies', spec.policyRefs], ['Helm charts', spec.helmCharts],
    ['Kustomize', spec.kustomizationRefs], ['Templates', spec.templateResourceRefs?.map((ref: any) => ref.resource)],
  ]
  const configured = sources.filter(([, refs]) => refs?.length)
  const sharedSource = spec.patchesFrom?.length > 0 || configured.some(([, refs]) => refs.some(ref =>
    ['ConfigMap', 'Secret', 'GitRepository', 'OCIRepository', 'Bucket'].includes(ref.kind) ||
    ref.valuesFrom?.length || /^(gitrepository|ocirepository|bucket):\/\//i.test(ref.repositoryURL)))
  return <>
    <Section title="Reconciliation" icon={Settings2}>
      <PropertyList>
        <Property label="State" value={facts.state} />
        {status.suspensionReason && <Property label="Reason" value={status.suspensionReason} />}
        <Property label="Sync mode" value={syncModeLabel(spec.syncMode)} />
        {spec.syncMode !== 'DryRun' && <Property label="Cleanup" value={<>
          {spec.stopMatchingBehavior === 'LeavePolicies' ? 'Leaves what it installed in place' : 'Removes what it installed'} when a cluster stops matching or the profile is deleted.
          {spec.syncMode === 'OneTime'
            ? ' Clusters that already have this profile keep the rule they got.'
            : (facts.results?.rollout || facts.state === 'Paused' || facts.state === 'Pause requested') && ' Clusters that haven’t received the latest version follow the rule they got.'}
        </>} />}
        {Number.parseInt(spec.maxUpdate, 10) > 0 && <Property label="Update limit" value={<>
          {typeof spec.maxUpdate === 'string' ? `${Number.parseInt(spec.maxUpdate, 10)}%` : spec.maxUpdate} at a time.
          {sharedSource && spec.syncMode !== 'OneTime' && spec.syncMode !== 'DryRun' && ' ConfigMap, Secret or Flux source edits can reach all clusters at once.'}
        </>} />}
        {spec.dependsOn?.length > 0 && <Property label="Depends on" value={
          <ul>{spec.dependsOn.map((name: string) => <li key={name}>
            <ResourceLink kind={data.kind} name={name} namespace={data.kind === 'Profile' ? metadata.namespace : ''} group={SVELTOS_CONFIG_GROUP} onNavigate={onNavigate} />
          </li>)}</ul>
        } />}
        {spec.tier != null && spec.tier !== 100 && <Property label="Priority" value={`${spec.tier} · Lower numbers win conflicts`} />}
        {!configured.length && <Property label="Sources" value="No sources configured" />}
        {configured.map(([label, refs]) => <Property key={label} label={`${label} (${refs.length})`} value={
          <ul>{refs.map((ref, i) => <li key={i}>
            {ref.helmChartAction === 'Uninstall'
              ? <>Uninstall release {[ref.releaseNamespace, ref.releaseName].filter(Boolean).join('/')}</>
              : ref.chartName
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
    {facts.results?.resume && <Section title="On resume" icon={CirclePlay}>
      <SveltosResume preview={facts.results.resume} spec={spec} />
    </Section>}
    {facts.results && <Results key={metadata.uid ?? `${metadata.namespace}/${metadata.name}`} data={data} state={facts.state} results={facts.results} onNavigate={onNavigate} />}
    {spec.clusterRefs?.length > 0 && <ClusterList title="Explicit clusters" refs={spec.clusterRefs} namespace={metadata.namespace} onNavigate={onNavigate} />}
    {!facts.results && <ClusterList title="Matching clusters" refs={status.matchingClusters} profile={spec.syncMode === 'DryRun' ? data : undefined} namespace={metadata.namespace} onNavigate={onNavigate}
      missing={status.reconciliationSuspended || facts.state === 'Pause requested' ? 'Not evaluated while paused or suspended' : 'Sveltos may have found no matches or may still need to evaluate the profile.'} />}
  </>
}

function Results({ data, state, results, inventory, onNavigate }: SveltosProps & { state: string; results: NonNullable<SveltosResourceFacts['results']> }) {
  const reverse = data.kind === 'SveltosCluster' || data.kind === 'Cluster'
  const profiles = data.kind === 'Cluster' ? 'Sveltos profiles' : 'Profiles'
  const { rollout, matchNotes, notMatching = [] } = results
  const rows = results.rows.filter(row => !row.outsideMatch)
  const others = results.rows.filter(row => row.outsideMatch)
  const entries = inventory?.entries ?? []
  const counts = new Map<string, number>()
  for (const { state } of rows) counts.set(state, (counts.get(state) ?? 0) + 1)
  const summary = Array.from(counts, ([state, n]) => `${n} ${state === 'No access' ? 'inaccessible' : state.toLowerCase()}`).join(' · ')
  const clusterIssue = reverse && managedClusterPaused(data) ? 'The cluster is paused.' : state === 'Not reported' ? 'Radar couldn’t confirm cluster readiness.'
    : ['Down', 'Not ready'].includes(state) ? `The cluster is ${state.toLowerCase()}.` : ''
  return <>
    <Section title={reverse ? profiles + ' on this cluster' : 'Matching clusters'} icon={Server}>
      {rows.length > 0 && !results.unavailable && <p className="mb-2 text-sm font-medium">{summary}</p>}
      {inventory && (inventory.notice || (!entries.length && results.rows.length > 0)) && <p className="mb-2 text-sm text-theme-text-secondary">
        {inventory.notice || 'No installations recorded yet.'}
      </p>}
      {matchNotes?.map(note => <p key={note} className="mb-2 text-sm text-theme-text-secondary [overflow-wrap:anywhere]">{note}</p>)}
      {results.unavailable && <p className="mb-2 text-sm text-theme-text-secondary">
        {rows.length ? 'Radar couldn’t load all delivery results. Only failures reported by profiles are shown.' : 'Radar couldn’t load delivery results for this cluster.'}
      </p>}
      {!rows.length && !results.unavailable && <p className="text-sm">No matches recorded.</p>}
      {rows.length > 0 && <>
          {reverse && clusterIssue && <p className="mb-2 text-sm text-warning-text">{clusterIssue} Results reflect the last report.</p>}
          {!reverse && data.spec?.syncMode === 'OneTime' && <p className="mb-2 text-sm">Later edits don’t reach clusters that already received this profile.</p>}
          {rollout && <p className="mb-2 text-sm">Rollout: {rollout.limit} at a time · {rollout.updated} updated · {rollout.updating} updating · {rollout.waiting} waiting
            {!!rollout.unreadable && ` · ${rollout.unreadable} with unknown position`}
          </p>}
          {rollout?.message && <p className="mb-2 text-sm text-warning-text [overflow-wrap:anywhere]">{rollout.message}</p>}
          <ResultRows entries={entries} data={data} rows={rows} onNavigate={onNavigate} />
        </>}
    </Section>
    {notMatching.length > 0 && <Section icon={Server} defaultExpanded={data.kind !== 'Cluster' && !rows.length} mountLazily
      title={`${reverse ? profiles + ' not on this cluster' : 'Clusters not matched'} (${notMatching.length})`}>
      <ResultRows entries={[]} data={data} rows={notMatching} onNavigate={onNavigate} />
    </Section>}
    {others.length > 0 && <Section title={reverse ? profiles + ' that no longer match this cluster' : 'Clusters that no longer match'} icon={Layers}>
      <ResultRows entries={entries} data={data} rows={others} onNavigate={onNavigate} />
    </Section>}
  </>
}

function ResultRows({ data, rows, entries, onNavigate }: SveltosProps & { rows: SveltosMatch[]; entries: ReturnType<typeof installations> }) {
  const [open, setOpen] = useState(false)
  const limit = 10
  const render = (row: SveltosMatch) => {
    const { target, clusterSummary, state } = row
    const { namespace, kind, name } = target
    const entry = entries.find(e => e.kind === kind && e.name === name)
    const reverse = data.kind === 'SveltosCluster' || data.kind === 'Cluster'
    return <div key={clusterSummary ? clusterSummary.namespace + '/' + clusterSummary.name : [namespace, kind, name].join('/')} className="space-y-1 py-2 text-sm [overflow-wrap:anywhere]">
      <div className="flex flex-wrap items-center gap-2">
        {state && <Badge colorClass={HEALTH_BADGE_COLORS[sveltosLevel(state)]}>{state}</Badge>}
        <Badge kind={kind}>{kind}</Badge>
        <ResourceLink className="min-w-0 text-left" {...target} label={[namespace, name].filter(Boolean).join('/')} onNavigate={onNavigate} />
        {state && !reverse && data.spec?.syncMode === 'DryRun' && !row.outsideMatch && <>· <ReportLink owner={{ kind: data.kind, name: data.metadata.name }}
          type={kind === 'Cluster' ? 'Capi' : 'Sveltos'} namespace={namespace} cluster={name} onNavigate={onNavigate} /></>}
        {clusterSummary && <>· <ResourceLink {...clusterSummary} label={clusterSummary.kind} title={clusterSummary.name} onNavigate={onNavigate} /></>}
      </div>
      {row.matchReason && <p className="text-theme-text-secondary">{row.matchReason}</p>}
      {state && entry && <Installed entry={entry} state={state} dry={state.startsWith('Dry run') || state === 'Would conflict'} onNavigate={onNavigate} />}
      {row.rolloutNote && <p>{row.rolloutNote}</p>}
      {row.reason && <p className="text-theme-text-secondary">{row.reason}</p>}
    </div>
  }
  return <>
    <div className="table-divide-subtle">{rows.slice(0, limit).map(render)}</div>
    {rows.length > limit && <Disclosure open={open} onOpenChange={setOpen} mountLazily summary={open ? 'Show fewer' : `Show ${rows.length - limit} more`}
      summaryClassName="border-t-subtle py-2 text-sm text-theme-text-secondary hover:text-theme-text-primary">
      <div className="table-divide-subtle">{rows.slice(limit).map(render)}</div>
    </Disclosure>}
  </>
}
