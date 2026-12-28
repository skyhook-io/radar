import { useState, type ReactNode } from 'react'
import { Filter, Server, Tags } from 'lucide-react'
import type { ResourceRef } from '../../../types/core'
import type { SveltosProps } from './SveltosRenderers'
import { toneTextClass } from '../../ui/status-tone'
import { Badge } from '../../ui/Badge'
import { ClusterList } from './SveltosExtraRenderers'
import { Disclosure } from '../../ui/Disclosure'
import { LabelSelectorDisplay, Property, PropertyList, ResourceLink, Section } from '../../ui/drawer-components'

type Navigation = Pick<SveltosProps, 'onNavigate'>

function Reference({ target, onNavigate }: Navigation & { target: ResourceRef }) {
  return <ResourceLink {...target} label={[target.namespace, target.name].filter(Boolean).join('/')} onNavigate={onNavigate} />
}

function Rows<T>({ rows, render, incomplete, omitted, empty }: {
  rows?: T[]
  render: (row: T) => ReactNode
  incomplete?: string
  omitted?: number
  empty: string
}) {
  const [open, setOpen] = useState(false)
  return <div className="space-y-2 text-sm [overflow-wrap:anywhere]">
    {incomplete && <p className="text-theme-text-secondary">{incomplete}</p>}
    {!rows?.length && !incomplete && empty && <p>{empty}</p>}
    <div className="table-divide-subtle">{rows?.slice(0, 10).map(render)}</div>
    {rows && rows.length > 10 && <Disclosure open={open} onOpenChange={setOpen} mountLazily summary={open ? 'Show fewer' : `Show ${rows.length - 10} more`}>
      <div className="table-divide-subtle">{rows.slice(10).map(render)}</div>
    </Disclosure>}
    {!!omitted && <p>{omitted} more omitted</p>}
  </div>
}

export function SetDetails({ data, facts, onNavigate }: SveltosProps) {
  const { spec = {}, status = {}, metadata = {} } = data
  const selection = facts?.selection
  return <>
    <Section title={selection ? `${selection.selected}/${spec.maxReplicas ?? 0} selected` : 'Clusters'} icon={Server}>
      <PropertyList>
        <Property label="Cluster selector" value={<LabelSelectorDisplay selector={spec.clusterSelector} emptyText="No label selector" />} />
        {!selection && <Property label="Cluster limit" value={spec.maxReplicas || '0 · selects no clusters'} />}
      </PropertyList>
      {selection?.blocker && <p className={`my-2 text-sm ${toneTextClass('unhealthy')} [overflow-wrap:anywhere]`}>{selection.blocker}</p>}
      {selection?.limitReason && <p className="my-2 text-sm">{selection.limitReason}</p>}
      {selection && <Rows rows={selection.clusters} incomplete={selection.clustersIncomplete ? 'Radar couldn’t check all clusters.' : undefined} omitted={selection.omittedClusters}
        empty="No clusters recorded." render={({ cluster, state, reason }) =>
          <div key={[cluster.kind, cluster.namespace, cluster.name].join('/')} className="py-2">
            <div className="flex flex-wrap items-center gap-2">
              <Badge severity={state === 'Selected' ? 'success' : 'neutral'}>{state}</Badge>
              <Badge kind={cluster.kind}>{cluster.kind}</Badge>
              <Reference target={cluster} onNavigate={onNavigate} />
            </div>
            <p className="text-theme-text-secondary">{reason}</p>
          </div>} />}
    </Section>
    {selection ? <Section title="Used by profiles" icon={Filter}>
      <Rows rows={selection.profiles} incomplete={selection.profilesIncomplete ? 'Radar couldn’t check all profiles.' : undefined} omitted={selection.omittedProfiles}
        empty="No profiles reference this set." render={profile =>
          <div key={profile.name} className="py-1">{profile.kind} <Reference target={profile} onNavigate={onNavigate} /></div>} />
    </Section> : <>
      <ClusterList title="Selected clusters" refs={status.selectedClusterRefs} namespace={metadata.namespace} onNavigate={onNavigate} />
      <ClusterList title="Matching clusters" refs={status.matchingClusterRefs} namespace={metadata.namespace} onNavigate={onNavigate} />
    </>}
  </>
}

function Script({ title, code }: { title: string; code?: string }) {
  if (!code) return null
  return <Disclosure summary={title}>
    <pre className="max-h-64 overflow-auto whitespace-pre-wrap break-words font-mono text-xs">{code}</pre>
  </Disclosure>
}

const comparisons: Record<string, string> = {
  GreaterThan: '>', LessThan: '<', Equal: '=', NotEqual: '≠', GreaterThanOrEqualTo: '≥', LessThanOrEqualTo: '≤',
}
const operations: Record<string, string> = { Equal: '=', Different: '≠', Has: 'present', DoesNotHave: 'absent' }

function Rules({ data }: Pick<SveltosProps, 'data'>) {
  const { spec = {} } = data
  const management = data.kind === 'ManagementClusterClassifier'
  const constraint = spec.deployedResourceConstraint
  const resources: {
    kind: string; group: string; version: string; namespace?: string; name?: string
    selector?: Record<string, unknown>
    labelFilters?: { key: string; operation: string; value?: string }[]
    includeDeletingResources?: boolean
    evaluate?: string
    evaluateCEL?: { name: string; rule: string }[]
  }[] = (management ? spec.matchResources : constraint?.resourceSelectors) ?? []
  const versions = spec.kubernetesVersionConstraints ?? []
  return <Section title="When labels apply" icon={Filter}>
    <div className="space-y-2 text-sm [overflow-wrap:anywhere]">
      {management ? <p>The Lua script runs on the management cluster and returns the clusters to label.</p>
        : !versions.length && !resources.length && !constraint?.aggregatedClassification && <p>No conditions. All evaluated clusters qualify.</p>}
      {versions.map(({ comparison, version }: { comparison: string; version: string }, i: number) =>
        <p key={i}>Kubernetes {comparisons[comparison] ?? comparison} {version}</p>)}
      {!!resources.length && !management && !constraint?.aggregatedClassification && <p>Each rule needs at least one matching resource.</p>}
      {resources.map((r, i) => <div key={i} className="space-y-1 border-l-subtle pl-3">
        <p className="font-medium">{r.kind} {r.name ? [r.namespace, r.name].filter(Boolean).join('/') : r.namespace && `in namespace ${r.namespace}`} · {[r.group, r.version].filter(Boolean).join('/')}</p>
        {r.selector && <LabelSelectorDisplay selector={r.selector} />}
        {r.labelFilters?.map((f, j) => <p key={j}>Label {f.key} {operations[f.operation] ?? f.operation} {f.value}</p>)}
        {r.includeDeletingResources && <p>Includes resources being deleted</p>}
        <Script title="Resource check (Lua)" code={r.evaluate} />
        {r.evaluateCEL?.map((rule) => <Script key={rule.name} title={`CEL · ${rule.name}`} code={rule.rule} />)}
      </div>)}
      <Script title="Combined check (Lua)" code={constraint?.aggregatedClassification} />
      <Script title="Cluster selection (Lua)" code={spec.classificationLua} />
    </div>
  </Section>
}

function Source({ target, onNavigate }: Navigation & { target: ResourceRef }) {
  return <>{target.kind} <Reference target={target} onNavigate={onNavigate} /></>
}

function Coverage({ facts }: Pick<SveltosProps, 'facts'>) {
  const result = facts?.classification
  const missing = [
    result?.reportsIncomplete && 'classification results',
    result?.clustersIncomplete && 'clusters',
    result?.ownersIncomplete && 'classifiers',
  ].filter((item): item is string => typeof item === 'string')
  return missing.length ? <p className="text-sm text-theme-text-secondary">Radar couldn’t check all {new Intl.ListFormat('en', { type: 'disjunction' }).format(missing)}.</p> : null
}

export function ClusterLabels({ data, facts, onNavigate }: Pick<SveltosProps, 'facts' | 'onNavigate' | 'data'>) {
  const result = facts?.classification
  const versionKey = 'projectsveltos.io/k8s-version'
  const version = data.kind === 'SveltosCluster' ? data.metadata?.labels?.[versionKey] : undefined
  const incomplete = result?.reportsIncomplete || result?.ownersIncomplete
  if (!result || (version === undefined && !result.labels?.length && !incomplete)) return null
  return <Section title="Labels from Sveltos" icon={Tags}>
    <Coverage facts={facts} />
    {version !== undefined && !result.labels?.some(row => row.key === versionKey) && <p className="mb-2 text-sm [overflow-wrap:anywhere]">
      <code className="text-xs">{versionKey}={version}</code> · Usually set by the Sveltos cluster manager
    </p>}
    <Rows rows={result.labels} omitted={result.omittedLabels} empty="" render={({ key, current, owner, expected, requests, omittedRequests }) =>
      <div key={key} className="space-y-1 py-2">
        <div><code className="text-xs">{key}{current === undefined ? ' (missing)' : '=' + (current || '""')}</code>
          {owner && <> · Managed by <Source target={owner} onNavigate={onNavigate} /></>}</div>
        {expected !== undefined && <p className="text-warning-text">Expected <code>{expected || '""'}</code></p>}
        {requests?.map(({ classifier, value }) => <p key={classifier.kind + classifier.name} className="text-theme-text-secondary">
          {owner ? 'Also requested by' : 'Requested by'} <Source target={classifier} onNavigate={onNavigate} /> as <code>{value || '""'}</code>
        </p>)}
        {!!omittedRequests && <p>{omittedRequests} more requests omitted</p>}
      </div>} />
  </Section>
}

export function ClassifierDetails({ data, facts, onNavigate }: SveltosProps) {
  const result = facts?.classification
  const constraint = data.spec?.deployedResourceConstraint
  const scripted = data.spec?.classificationLua || constraint?.aggregatedClassification
    || constraint?.resourceSelectors?.some((r: { evaluate?: string; evaluateCEL?: unknown[] }) => r.evaluate || r.evaluateCEL?.length)
  const clusters = result?.clusters
  const total = (clusters?.length ?? 0) + (result?.omittedClusters ?? 0)
  return <>
    <Section title="Labels" icon={Tags}>
      {!data.spec?.classifierLabels?.length && <p className="text-sm">No labels requested.</p>}
      <div className="space-y-1 [overflow-wrap:anywhere] font-mono text-xs">
        {data.spec?.classifierLabels?.map(({ key, value }: { key: string; value: string }) => <div key={key}>{key}={value}</div>)}
      </div>
    </Section>
    <Rules data={data} />
    {result && <Section title="Clusters" icon={Server}>
      <div className="space-y-2 text-sm">
        {result.failure && <p className={`${toneTextClass('unhealthy')} [overflow-wrap:anywhere]`}>{result.failure}</p>}
        <Coverage facts={facts} />
        {!!total && <p>{total} {total === 1 ? 'cluster' : 'clusters'}{result.reportsIncomplete && ' in view'}</p>}
        {scripted && (!!result.omittedClusters || clusters?.some(r => r.state === 'No match reported')) &&
          <p className="text-theme-text-secondary">A script can fail silently. Check the Sveltos agent logs for unexpected results.</p>}
        <Rows rows={clusters} omitted={result.omittedClusters} empty={result.reportsIncomplete || result.failure ? '' : 'No clusters reported.'}
          render={({ cluster, state, reason, labels, omittedLabels, unchecked, verifiedLabels }) =>
            <div key={[cluster.kind, cluster.namespace, cluster.name].join('/')} className="space-y-1 py-2">
              <div className="flex flex-wrap items-center gap-2">
                <Badge severity={state === 'Failed' ? 'error' : state === 'Labeled' ? 'success'
                  : ['Label held', 'Missing', 'Value changed'].includes(state) ? 'warning' : 'neutral'}>{state}</Badge>
                <Badge kind={cluster.kind}>{cluster.kind}</Badge>
                <Reference target={cluster} onNavigate={onNavigate} />
              </div>
              {reason && <p className="text-theme-text-secondary">{reason}</p>}
              {!!verifiedLabels && verifiedLabels < data.spec?.classifierLabels?.length && <p>{verifiedLabels} of {data.spec.classifierLabels.length} labels set</p>}
              {unchecked && <p>Radar couldn’t check this cluster.</p>}
              {labels?.map(label => <p key={label.key} className="text-theme-text-secondary">
                <code>{label.key}</code>{label.state === 'Blocked'
                  ? <> is managed by {label.holder ? <Source target={label.holder} onNavigate={onNavigate} /> : 'another classifier'}.
                    {label.current !== undefined && <> Current value: <code>{label.current || '""'}</code>.</>}</>
                  : label.state === 'No longer requested' ? ' is no longer requested.'
                  : <> {label.current === undefined ? 'is missing' : <>is <code>{label.current || '""'}</code></>}. Expected <code>{label.requested || '""'}</code>.</>}
              </p>)}
              {!!omittedLabels && <p>{omittedLabels} more labels omitted</p>}
            </div>} />
      </div>
    </Section>}
  </>
}
