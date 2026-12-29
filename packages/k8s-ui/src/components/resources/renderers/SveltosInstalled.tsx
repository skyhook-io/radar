import { TimeValue } from '../../ui/ScheduleValue'
import { naturalSort } from '../../../utils/natural-sort'
import { SveltosList } from './SveltosList'
import { SVELTOS_CLUSTER_GROUP, SVELTOS_CONFIG_GROUP } from '../resource-utils-sveltos'
import { Layers } from 'lucide-react'
import { pluralize } from '../../../utils/pluralize'
import { Disclosure } from '../../ui/Disclosure'
import { ResourceLink, Section } from '../../ui/drawer-components'
import type { SveltosProps } from './SveltosRenderers'

interface Feature {
  charts?: { namespace?: string; releaseName: string; chartVersion?: string; lastAppliedTime?: string }[]
  resources?: { kind: string; name: string; namespace?: string; group?: string; deploymentType?: string; lastAppliedTime?: string }[]
}

export interface RecordStatus {
  clusterProfileResources?: { clusterProfileName: string; Features?: Feature[] }[]
  profileResources?: { profileName: string; Features?: Feature[] }[]
}

export interface Inventory {
  entries?: Entry[]
  notice?: string
}

export function installations(status?: RecordStatus) {
  return [
    ...(status?.clusterProfileResources ?? []).map(entry => ({ kind: 'ClusterProfile', name: entry.clusterProfileName, features: entry.Features })),
    ...(status?.profileResources ?? []).map(entry => ({ kind: 'Profile', name: entry.profileName, features: entry.Features })),
  ].map(({ kind, name, features = [] }) => ({
    kind, name,
    charts: features.flatMap(f => f.charts ?? []),
    objects: features.flatMap(f => f.resources ?? []),
  })).filter(entry => entry.charts.length || entry.objects.length)
}

type Entry = ReturnType<typeof installations>[number]

export function installationWarning(state?: string, dry?: boolean, empty = false) {
  const failed = state === 'Failed' || state === 'In conflict'
  if (empty) return !dry && failed
    ? 'Nothing recorded. The last attempt failed, so earlier items may still be on the cluster.'
    : 'Nothing recorded yet.'
  if (dry) return 'Sveltos recorded these items earlier. Check the cluster to see what’s installed.'
  if (failed) return 'The last attempt failed, so this list may omit items still on the cluster.'
}

export function Installed({ entry, state, dry, onNavigate, profile, expanded = false }: {
  entry: Entry
  state?: string
  dry?: boolean
  onNavigate?: SveltosProps['onNavigate']
  profile?: boolean
  expanded?: boolean
}) {
  const warning = installationWarning(state, dry)
  const { charts, objects } = entry
  const counts = [charts.length && pluralize(charts.length, 'Helm release'), objects.length && pluralize(objects.length, 'object')].filter(Boolean).join(' · ')
  const items = [...charts, ...objects]
  const hasLocal = objects.some(obj => obj.deploymentType === 'Local')
  const path = (item: typeof items[number]) => [item.namespace, 'releaseName' in item ? item.releaseName : item.name].filter(Boolean).join('/')
  const render = (item: typeof items[number], i: number) => {
    const applied = item.lastAppliedTime && <span className="text-theme-text-tertiary"> · Applied <TimeValue timestamp={item.lastAppliedTime} /></span>
    if ('releaseName' in item) {
      const { chartVersion } = item
      return <li key={i}>{['Helm', path(item), chartVersion && `chart ${chartVersion}`].filter(Boolean).join(' · ')}{applied}</li>
    }
    const { kind, group, namespace, name, deploymentType } = item
    const label = path(item)
    return <li key={i}>{kind} {deploymentType === 'Local'
      ? <><ResourceLink kind={kind} group={group} namespace={namespace} name={name} label={label} onNavigate={onNavigate} /> · Management cluster</>
      : <>{label}{hasLocal && ' · Target cluster'}</>}{applied}</li>
  }
  const summaryClassName = 'text-sm text-theme-text-secondary hover:text-theme-text-primary'
  const list = <div className="space-y-1 text-sm [overflow-wrap:anywhere]">
    {charts.length > 0 && <p className="text-theme-text-secondary">Sveltos records Helm releases on the target cluster without listing their contents.</p>}
    <SveltosList items={items} placeholder="Search by kind, namespace or name"
      search={item => `${'releaseName' in item ? 'Helm' : item.kind} ${path(item)}`}>
      {page => <ul>{page.map(render)}</ul>}
    </SveltosList>
  </div>
  return expanded ? <><p className="text-sm font-medium">{counts}</p>{warning && <p className="text-sm">{warning}</p>}{list}</>
    : <Disclosure mountLazily summaryClassName={summaryClassName}
        summary={<>{counts}
          {dry ? ' recorded · check the cluster' : warning ? ' recorded · list may be incomplete' : !profile && ' recorded'}
        </>}><div className="pl-5">{list}</div></Disclosure>
}

export function Configuration({ data, onNavigate }: SveltosProps) {
  const entries = naturalSort(installations(data.status), entry => entry.name)
  const { namespace, labels } = data.metadata ?? {}
  const cluster = labels?.['projectsveltos.io/cluster-name']
  const type = labels?.['projectsveltos.io/cluster-type']
  const kind = type === 'Sveltos' ? 'SveltosCluster' : type === 'Capi' ? 'Cluster' : undefined
  return <Section title="Installed by Sveltos" icon={Layers}>
    {cluster && kind && namespace && <p className="mb-2 text-sm">{kind} <ResourceLink kind={kind} name={cluster} namespace={namespace}
      group={kind === 'Cluster' ? 'cluster.x-k8s.io' : SVELTOS_CLUSTER_GROUP} label={`${namespace}/${cluster}`} onNavigate={onNavigate} /></p>}
    {entries.length ? <>
      <p className="mb-2 text-sm text-theme-text-secondary">Failed attempts can leave gaps in this list. Dry runs leave earlier records in place.</p>
      <SveltosList items={entries} search={entry => `${entry.kind} ${entry.name}`} placeholder="Search profiles">
        {page => page.map(entry => <div key={entry.kind + '/' + entry.name} className="py-1 [overflow-wrap:anywhere]">
          <ResourceLink group={SVELTOS_CONFIG_GROUP} kind={entry.kind} name={entry.name} namespace={entry.kind === 'Profile' ? namespace : ''}
            label={`${entry.kind} ${entry.name}`} onNavigate={onNavigate} className="min-w-0 text-left text-sm" />
          <Installed entry={entry} profile onNavigate={onNavigate} />
        </div>)}
      </SveltosList>
    </> : <p className="text-sm">Nothing recorded yet.</p>}
  </Section>
}
