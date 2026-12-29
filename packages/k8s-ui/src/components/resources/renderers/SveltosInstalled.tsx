import { useState } from 'react'
import { Layers } from 'lucide-react'
import { pluralize } from '../../../utils/pluralize'
import { Disclosure } from '../../ui/Disclosure'
import { ResourceLink, Section } from '../../ui/drawer-components'
import type { SveltosProps } from './SveltosRenderers'

interface Feature {
  charts?: { namespace?: string; releaseName: string; chartVersion?: string }[]
  resources?: { kind: string; name: string; namespace?: string; group?: string; deploymentType?: string }[]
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
  if (dry) return 'These items were installed before the profile switched to dry run.'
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
  const [open, setOpen] = useState(false)
  const warning = installationWarning(state, dry)
  const { charts, objects } = entry
  const counts = [charts.length && pluralize(charts.length, 'Helm release'), objects.length && pluralize(objects.length, 'object')].filter(Boolean).join(' · ')
  const items = [...charts, ...objects]
  const hasLocal = objects.some(obj => obj.deploymentType === 'Local')
  const render = (item: typeof items[number], i: number) => {
    if ('releaseName' in item) {
      const { namespace, releaseName, chartVersion } = item
      return <li key={i}>{['Helm', [namespace, releaseName].filter(Boolean).join('/'), chartVersion && `chart ${chartVersion}`].filter(Boolean).join(' · ')}</li>
    }
    const { kind, group, namespace, name, deploymentType } = item
    const label = [namespace, name].filter(Boolean).join('/')
    return <li key={i}>{kind} {deploymentType === 'Local'
      ? <><ResourceLink kind={kind} group={group} namespace={namespace} name={name} label={label} onNavigate={onNavigate} /> · Management cluster</>
      : <>{label}{hasLocal && ' · Target cluster'}</>}</li>
  }
  const limit = 10
  const summaryClassName = 'text-sm text-theme-text-secondary hover:text-theme-text-primary'
  const list = <div className="space-y-1 text-sm [overflow-wrap:anywhere]">
      {charts.length > 0 && <p className="text-theme-text-secondary">Sveltos records Helm releases on the target cluster without listing their contents.</p>}
      <ul>{items.slice(0, limit).map(render)}</ul>
      {items.length > limit && <Disclosure mountLazily open={open} onOpenChange={setOpen} summaryClassName={summaryClassName} summary={open ? 'Show fewer' : `Show ${items.length - limit} more`}>
        <ul>{items.slice(limit).map(render)}</ul>
      </Disclosure>}
    </div>
  return expanded ? <><p className="text-sm font-medium">{counts}</p>{warning && <p className="text-sm">{warning}</p>}{list}</>
    : <Disclosure mountLazily summaryClassName={summaryClassName}
        summary={<>{profile && `${entry.kind} ${entry.name} · `}{counts}
          {dry ? ' · before dry run' : warning ? ' recorded · list may be incomplete' : !profile && ' recorded'}
        </>}><div className="pl-5">{list}</div></Disclosure>
}

export function Configuration({ data, onNavigate }: SveltosProps) {
  const entries = installations(data.status)
  return <Section title="Installed by Sveltos" icon={Layers}>
    {entries.length ? <>
      <p className="mb-2 text-sm text-theme-text-secondary">Failed attempts can leave gaps in this list. Dry runs leave earlier records in place.</p>
      {entries.map(entry => <Installed key={entry.kind + '/' + entry.name} entry={entry} profile onNavigate={onNavigate} />)}
    </> : <p className="text-sm">Nothing recorded yet.</p>}
  </Section>
}
