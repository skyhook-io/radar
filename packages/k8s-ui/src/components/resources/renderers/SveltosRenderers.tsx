import { RegisteredCluster } from '../../shared/RegisteredCluster'
import { DryRunOverview, PreviewDetails } from './SveltosDryRun'
import { SveltosContents, sourceField } from './SveltosContents'
import { controllerText, fluxChart, fluxKinds, isClusterTemplate } from '../../gitops/sveltos-source'
import { scanLimit, SveltosList } from './SveltosList'
import { Badge } from '../../ui/Badge'
import { CirclePlay, Layers, Server, Settings2 } from 'lucide-react'
import type { ResourceRef } from '../../../types/core'
import type { SveltosPlan, SveltosMatch, SveltosResourceFacts } from '../../../types/sveltos'
import { SveltosResume } from '../../gitops/SveltosResume'
import { SveltosTargetDiagnostics } from '../../gitops/SveltosTargetDiagnostics'
import { HEALTH_BADGE_COLORS } from '../../../utils/badge-colors'
import { nextWindowChange, SVELTOS_CLUSTER_GROUP, sveltosLevel } from '../../gitops/sveltos-display'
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
    const registration = clusterKind && spec.clusterNamespace && spec.clusterName
      ? { kind: clusterKind, group: clusterKind === 'Cluster' ? 'cluster.x-k8s.io' : SVELTOS_CLUSTER_GROUP, namespace: spec.clusterNamespace, name: spec.clusterName }
      : undefined
    const target = [spec.clusterNamespace, spec.clusterName].filter(Boolean).join('/')
    return <>
      <Section title={report ? "Dry run" : "Delivery"} icon={Layers}>
        <PropertyList>
          <Property label="Profile" value={owner ? <ResourceLink kind={owner.kind} name={owner.name} namespace={owner.kind === 'Profile' ? metadata.namespace : ''} group={SVELTOS_CONFIG_GROUP} label={`${owner.kind} ${owner.name}`} onNavigate={onNavigate} /> : 'Not reported'} />
          <Property label="Cluster" value={registration
            ? <span className="inline-flex flex-wrap items-center gap-2">
                <ResourceLink {...registration} label={target} onNavigate={onNavigate} />
                <RegisteredCluster registration={registration} />
              </span>
            : target || 'Not reported'} />
          {report ? <Property label="Result" value={dryRun(data).result} /> : <>
            <Property label="Sync mode" value={syncModeLabel(spec.clusterProfileSpec?.syncMode)} />
            {facts?.paused && <Property label="Reconciliation" value="Paused · showing recorded results" />}
            {status.suspensionReason && <Property label="Reason" value={controllerText(status.suspensionReason)} />}
            {status.failureMessage && <Property label="Failure" value={controllerText(status.failureMessage)} />}
            {facts?.dependencies && <Property label="Dependencies" value={controllerText(facts.dependencies)} />}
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
    <ClusterLabels facts={facts} onNavigate={onNavigate} />
    {facts.results && <Results key={metadata.uid ?? `${metadata.namespace}/${metadata.name}`} data={data} state={facts.state} inventory={inventory} results={facts.results} onNavigate={onNavigate} />}
  </>
  if (data.kind === 'SveltosCluster') {
    const change = nextWindowChange(data)
    return <>
      <Section title="Cluster registration" icon={Server}>
        <PropertyList>
          <RegisteredCluster label="Managed cluster" registration={{
            kind: 'SveltosCluster', group: SVELTOS_CLUSTER_GROUP, namespace: metadata.namespace, name: metadata.name,
          }} />
          {status.ready != null && <Property label="Ready" value={status.ready ? 'Yes' : 'No'} />}
          {status.connectionStatus && <Property label="Controller status" value={status.connectionStatus} />}
          {status.failureMessage && <Property label="Last failure" value={controllerText(status.failureMessage)} />}
          <Property label="Kubernetes version" value={status.version || 'Not reported'} />
          <Property label="Mode" value={spec.pullMode ? 'Pull' : 'Push'} />
          <Property label="Paused" value={spec.paused ? 'Yes' : 'No'} />
          {spec.activeWindow && <Property label="Update window" value={change ? `${spec.paused ? 'Opens' : 'Closes'} ${change}` : 'Scheduled'} />}
          {spec.workloadIdentity && <Property label="Authentication" value="Workload identity" />}
          {facts.kubeconfigSecret && <Property label="Kubeconfig Secret" value={<ResourceLink kind="Secret" namespace={metadata.namespace} name={facts.kubeconfigSecret} onNavigate={onNavigate} />} />}
          {spec.pullMode && <Property label="Last agent report" value={<TimeValue timestamp={status.agentLastReportTime} fallback="Not reported" />} />}
        </PropertyList>
      </Section>
      <ClusterLabels facts={facts} onNavigate={onNavigate} />
      {facts.results && <Results key={metadata.uid ?? `${metadata.namespace}/${metadata.name}`} data={data} state={facts.state} inventory={inventory} results={facts.results} onNavigate={onNavigate} />}
    </>
  }
  const setKind = data.kind === 'Profile' ? 'Set' : 'ClusterSet'
  const profileNamespace = data.kind === 'Profile' ? metadata.namespace : undefined
  const sources = [spec.policyRefs, spec.helmCharts, spec.kustomizationRefs, spec.templateResourceRefs?.map((ref: any) => ref.resource)]
  const sharedSource = spec.patchesFrom?.length > 0 || sources.some(refs => refs?.some((ref: any) =>
    ['ConfigMap', 'Secret', ...fluxKinds].includes(ref.kind) ||
    ref.valuesFrom?.length || fluxChart(ref.repositoryURL || '')))
  const profileLinks = (names: string[]) => <ul>{names.map(name => <li key={name}>
    {isClusterTemplate(name) ? sourceField(name) : <ResourceLink kind={data.kind} name={name}
      namespace={profileNamespace} group={SVELTOS_CONFIG_GROUP} onNavigate={onNavigate} />}
  </li>)}</ul>
  return <>
    <Section title="Reconciliation" icon={Settings2}>
      <PropertyList>
        <Property label="State" value={facts.state} />
        {status.suspensionReason && <Property label="Reason" value={controllerText(status.suspensionReason)} />}
        <Property label="Sync mode" value={syncModeLabel(spec.syncMode)} />
        {spec.syncMode === 'DryRun' && <Property label="Cleanup" value={metadata.deletionTimestamp
          ? <span className="text-warning-text">To finish deletion, switch to Continuous. This can remove installed resources.</span>
          : 'Deleting this profile can wait until it leaves dry run.'} />}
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
        {spec.dependsOn?.length > 0 && <Property label="Depends on" value={profileLinks(spec.dependsOn)} />}
        {spec.tier != null && spec.tier !== 100 && <Property label="Priority" value={`${spec.tier} · Lower numbers win conflicts`} />}
        {spec.syncMode !== 'DryRun' && spec.continueOnConflict && <Property label="On conflict" value="Try the remaining resources" />}
        {spec.syncMode !== 'DryRun' && spec.continueOnError && <Property label="On error" value="Try the remaining resources" />}
        {spec.maxConsecutiveFailures != null && <Property label="Deployment retries"
          value={spec.maxConsecutiveFailures <= 1 ? 'Stop after one failure per feature' : `Stop after ${spec.maxConsecutiveFailures.toLocaleString()} consecutive failures per feature`} />}
        {spec.transitionFrom?.length > 0 && <Property label="Replaces" value={profileLinks(spec.transitionFrom)} />}
        {spec.setRefs?.length > 0 && <Property label={setKind === 'Set' ? 'Sets' : 'Cluster sets'} value={
          <ul>{spec.setRefs.map((name: string) => <li key={name}>
            <ResourceLink kind={setKind} name={name} namespace={setKind === 'Set' ? metadata.namespace : ''} group={SVELTOS_CLUSTER_GROUP} onNavigate={onNavigate} />
          </li>)}</ul>
        } />}
        <Property label="Cluster selector" value={<LabelSelectorDisplay selector={spec.clusterSelector} emptyText="No label selector specified" />} />
      </PropertyList>
    </Section>
    <SveltosContents spec={spec} profileNamespace={profileNamespace} onNavigate={onNavigate} />
    {facts.results?.resume && <Section title="On resume" icon={CirclePlay}>
      <SveltosResume preview={facts.results.resume} spec={spec} />
    </Section>}
    {facts.results && <Results key={metadata.uid ?? `${metadata.namespace}/${metadata.name}`} data={data} state={facts.state} results={facts.results} onNavigate={onNavigate} />}
    {spec.clusterRefs?.length > 0 && <ClusterList title="Explicit clusters" refs={spec.clusterRefs} namespace={metadata.namespace} onNavigate={onNavigate} />}
    {!facts.results && <ClusterList title="Matching clusters" refs={status.matchingClusters} profile={spec.syncMode === 'DryRun' ? data : undefined} namespace={metadata.namespace} onNavigate={onNavigate}
      missing={status.reconciliationSuspended || facts.state === 'Pause requested' ? 'Not evaluated while paused or suspended' : 'Sveltos may have found no matches or may still need to evaluate the profile.'} />}
  </>
}

function resultSummary(rows: SveltosMatch[]) {
  const counts = new Map<string, number>()
  for (const { state } of rows) {
    if (state) counts.set(state, (counts.get(state) ?? 0) + 1)
  }
  return Array.from(counts, ([state, n]) => `${n} ${state === 'No access' ? 'inaccessible' : state.toLowerCase()}`).join(' · ')
}

function Results({ data, state, results, inventory, onNavigate }: SveltosProps & { state: string; results: NonNullable<SveltosResourceFacts['results']> }) {
  const reverse = data.kind === 'SveltosCluster' || data.kind === 'Cluster'
  const profiles = data.kind === 'Cluster' ? 'Sveltos profiles' : 'Profiles'
  const { rollout, matchNotes, notMatching = [] } = results
  const rows = results.rows.filter(row => !row.outsideMatch)
  const others = results.rows.filter(row => row.outsideMatch)
  const plans = !reverse && data.spec?.syncMode === 'DryRun' && (results.partialSummaries || results.rows.some(row => row.preview)) ? results.plans ?? {} : undefined
  const grouped = plans && results.rows.length > 2
  const entries = inventory?.entries ?? []
  const summary = (!plans || grouped) && rows.length <= scanLimit && !results.unavailable ? resultSummary(rows) : ''
  const clusterIssue = reverse && managedClusterPaused(data) ? 'The cluster is paused.' : state === 'Not reported' ? 'Radar couldn’t confirm cluster readiness.'
    : ['Down', 'Not ready'].includes(state) ? `The cluster is ${state.toLowerCase()}.` : ''
  const caveats = plans && <div className="mb-2 space-y-1 text-sm text-theme-text-secondary">
    {results.partialSummaries && <p className="text-warning-text">Radar can’t check all ClusterSummaries. Former matches and removals may be missing.</p>}
    {results.rows.some(row => row.preview?.plan) && <p>Reports can lag edits or omit changes.</p>}
    {results.rows.some(row => row.preview?.pullUpgrade) && <p>In pull mode, Sveltos can report an upgrade for a first install or downgrade.</p>}
    {[data.spec.policyRefs, data.spec.kustomizationRefs].some(refs => Array.isArray(refs) && refs.some(ref => ref?.deploymentType === 'Local')) && <p>Reports can omit changes on the management cluster.</p>}
  </div>
  return <>
    {grouped && <Section title="Dry run" icon={Layers}>
      {caveats}
      <DryRunOverview rows={results.rows} plans={plans} keepsResources={data.spec.stopMatchingBehavior === 'LeavePolicies'} onNavigate={onNavigate} />
    </Section>}
    <Section title={reverse ? profiles + ' on this cluster' : 'Matching clusters'} icon={Server}>
      {!grouped && caveats}
      {summary && <p className="mb-2 text-sm font-medium">{summary}</p>}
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
          {rollout?.message && <p className="mb-2 text-sm text-warning-text [overflow-wrap:anywhere]">{controllerText(rollout.message)}</p>}
          <ResultRows plans={grouped ? undefined : plans} entries={entries} data={data} rows={rows} onNavigate={onNavigate} />
        </>}
    </Section>
    {notMatching.length > 0 && <Section icon={Server} defaultExpanded={data.kind !== 'Cluster' && !rows.length} mountLazily
      title={`${reverse ? profiles + ' not on this cluster' : 'Clusters not matched'} (${notMatching.length})`}>
      <ResultRows entries={[]} data={data} rows={notMatching} onNavigate={onNavigate} />
    </Section>}
    {others.length > 0 && <Section title={reverse ? profiles + ' that no longer match this cluster' : 'Clusters that no longer match'} icon={Layers}>
      <ResultRows plans={grouped ? undefined : plans} entries={entries} data={data} rows={others} onNavigate={onNavigate} />
    </Section>}
  </>
}

function ResultRows({ data, rows, entries, onNavigate, plans }: SveltosProps & { plans?: Record<string, SveltosPlan>; rows: SveltosMatch[]; entries: ReturnType<typeof installations> }) {
  const render = (row: SveltosMatch) => {
    const { target, clusterSummary, state } = row
    const { namespace, kind, name } = target
    const blocker = row.blockers?.[0]
    const waiting = state === 'Blocked' && blocker?.clusterSummary &&
      row.reason === `${blocker.profile.kind} ${blocker.profile.name} is a dependency and it is not fully deployed yet`
    const delay = `${blocker?.clusterSummary?.name} still depends on this profile and has not been removed yet`
    const dependent = blocker?.clusterSummary && row.reason?.startsWith(delay)
    const reason = waiting ? undefined : dependent ? row.reason?.slice(delay.length).replace(/^\./, '').trim() : row.reason
    const entry = entries.find(e => e.kind === kind && e.name === name)
    const reverse = data.kind === 'SveltosCluster' || data.kind === 'Cluster'
    return <div key={clusterSummary ? clusterSummary.namespace + '/' + clusterSummary.name : [namespace, kind, name].join('/')} className="space-y-1 py-2 text-sm [overflow-wrap:anywhere]">
      <div className="flex flex-wrap items-center gap-2">
        {state && <Badge colorClass={HEALTH_BADGE_COLORS[sveltosLevel(state)]}>{state}</Badge>}
        <Badge kind={kind}>{kind}</Badge>
        <ResourceLink className="min-w-0 text-left" {...target} label={[namespace, name].filter(Boolean).join('/')} onNavigate={onNavigate} />
        {state && !reverse && <RegisteredCluster registration={target} />}
        {state && !reverse && data.spec?.syncMode === 'DryRun' && (row.preview ? row.preview.report : !row.outsideMatch) && <>· <ReportLink owner={{ kind: data.kind, name: data.metadata.name }}
          type={kind === 'Cluster' ? 'Capi' : 'Sveltos'} namespace={namespace} cluster={name} onNavigate={onNavigate} /></>}
        {clusterSummary && <>· <ResourceLink {...clusterSummary} label={clusterSummary.kind} title={clusterSummary.name} onNavigate={onNavigate} /></>}
      </div>
      {row.preview && data.spec?.syncMode === 'DryRun' && plans && <PreviewDetails row={row} plans={plans} />}
      {row.matchReason && <p className="text-theme-text-secondary">{row.matchReason}</p>}
      {state && entry && <Installed entry={entry} state={state} dry={state.startsWith('Dry run') || state === 'Would conflict'} onNavigate={onNavigate} />}
      {row.rolloutNote && <p>{row.rolloutNote}</p>}
      {row.blockers?.map(({ object, profile, clusterSummary: delivery }) => <div key={[profile.kind, profile.namespace, profile.name].join('/')} className="flex flex-wrap items-center gap-x-2">
        {dependent ? 'Still needed by' : state === 'Blocked' ? 'Waiting for' : object ? `${object} is already managed by` : 'Already managed by'}
        <ResourceLink {...profile} className="min-w-0 text-left" label={`${profile.kind} ${profile.name}`} onNavigate={onNavigate} />
        {delivery && <>· <ResourceLink {...delivery} label={`${dependent ? 'Dependent' : state === 'Blocked' ? 'Dependency' : 'Owner'} delivery for ${profile.name}`} title={delivery.name} className="min-w-0 text-left" onNavigate={onNavigate} /></>}
      </div>)}
      {reason && <p className="text-theme-text-secondary">{controllerText(reason)}</p>}
    </div>
  }
  return <SveltosList items={rows} search={({ target }) => [target.namespace, target.name].filter(Boolean).join('/')}
    placeholder={data.kind === 'Cluster' || data.kind === 'SveltosCluster' ? 'Search profiles' : 'Search clusters'}
    result={row => row.state}>
    {page => <div className="table-divide-subtle">{page.map(render)}</div>}
  </SveltosList>
}
