import { naturalSort } from '../../../utils/natural-sort'
import { formatCompactAge } from '../../../utils/format'
import { controllerText } from '../../gitops/sveltos-source'
import { useState } from 'react'
import type { ResourceRef } from '../../../types/core'
import type { SveltosMatch, SveltosPlan, SveltosResult } from '../../../types/sveltos'
import { Disclosure } from '../../ui/Disclosure'
import { ResourceLink } from '../../ui/drawer-components'
import { reportCounts, SVELTOS_CONFIG_GROUP } from '../resource-utils-sveltos'
import { SveltosList } from './SveltosList'
import { ReportAction } from './SveltosReport'

const notes: Record<string, string> = {
  'Agent entries missing': 'No Helm objects in the report',
  'Summary unavailable': 'Can’t read the ClusterSummary',
  Conflict: 'Would conflict',
  'In conflict': 'In conflict',
  Waiting: 'Waiting for its turn',
  Unreadable: 'Can’t read ClusterReports',
  Unavailable: 'Report data unavailable',
  Missing: 'No report found',
  Empty: 'Empty report',
  Failed: 'Preview failed',
  'No summary': 'No ClusterSummary recorded',
  'Previous mode': 'Previous mode still recorded · changes may go live',
  'Different settings': 'ClusterSummary differs from this profile',
  'Previous match': 'ClusterSummary still lists sources',
  'Removal unconfirmed': 'No clear removal preview',
  'On hold': 'Reconciliation on hold',
  Paused: 'Paused',
  Blocked: 'Blocked',
  'Cleaning up': 'Cleaning up',
  'Not reported': 'Waiting for feature results',
  'In progress': 'In progress',
  Pending: 'Pending',
  Partial: 'Some features have no entries',
}

const sources: Record<string, string> = {
  releaseReports: 'Helm releases', resourceReports: 'Manifests',
  kustomizeResourceReports: 'Kustomize', helmResourceReports: 'Helm resources',
}
type Plans = Record<string, SveltosPlan>

function Objects({ plan }: { plan: SveltosPlan }) {
  const { priority } = reportCounts(new Map(Object.entries(plan.counts)))
  if (!plan.objects) return <p>Open a report to see the objects.</p>
  const items = [...plan.objects].sort((a, b) => priority(a.action) - priority(b.action))
  return <SveltosList items={items} placeholder="Search objects" filterLabel="Plan actions" result={item => item.action}
    search={item => [item.kind, item.group, item.namespace, item.name, item.action, sources[item.source]].join(' ')}>
    {page => page.map((item, i) => <div key={i} className="flex flex-wrap items-center gap-2 py-1">
      <ReportAction row={item.source === 'releaseReports'
        ? { action: item.action, chartName: item.name, releaseNamespace: item.namespace, chartVersion: item.chartVersion }
        : { action: item.action, resource: { ...item, group: item.group || '' } }} />
      <span className="text-xs text-theme-text-secondary">{[sources[item.source], item.group].filter(Boolean).join(' · ')}</span>
    </div>)}
  </SveltosList>
}

function summaryOutcome(row: SveltosMatch) {
  if (row.state === 'Dry run failed' || row.state === 'Failed') return 'Failed'
  if (row.state === 'In conflict') return 'In conflict'
  if (row.state === 'Would conflict') return 'Conflict'
}

function outline(row: SveltosMatch, plans: Plans, inline = false) {
  const plan = row.preview?.plan ? plans[row.preview.plan] : undefined
  const state = row.preview?.state
  const counts = plan?.counts
  const outcome = summaryOutcome(row)
  const previous = row.preview?.previousMode || state === 'Previous mode'
  const risk = previous || outcome || counts?.Error || counts?.Conflict || state === 'Conflict' || state === 'Failed'
  const rank = counts?.Delete ? 0 : risk ? 1 : state ? 2 : counts && Object.keys(counts).every(a => a === 'No Action') ? 4 : 3
  const parts: string[] = []
  if (previous) parts.push(notes['Previous mode'])
  if (!inline && outcome && !(outcome === 'Conflict' && counts?.Conflict)) parts.push(notes[outcome])
  const redundant = state === 'Previous mode' || state === outcome || (state === 'Conflict' && counts?.Conflict) ||
    (inline && (state === row.state || (state === 'Waiting' && (row.reason || row.rolloutNote))))
  if (state && !redundant) parts.push(notes[state] ?? state)
  if (plan) {
    const objects = new Map<string, number>()
    for (const [action, count] of Object.entries(plan.counts)) {
      const n = count - (plan.releases?.[action] ?? 0)
      if (n) objects.set(action, n)
    }
    if (plan.releases) parts.push('Reported releases: ' + reportCounts(new Map(Object.entries(plan.releases))).result)
    if (objects.size) parts.push((plan.releases ? 'Objects: ' : '') + reportCounts(objects).result)
  }
  return { plan, rank, label: parts.filter(Boolean).join(' · ') }
}

function evaluated(rows: SveltosMatch[]) {
  let oldest = '', newest = ''
  for (const { preview } of rows) {
    if (preview?.oldest && (!oldest || preview.oldest < oldest)) oldest = preview.oldest
    if (preview?.newest && preview.newest > newest) newest = preview.newest
  }
  if (!oldest) return ''
  const ages = [...new Set([formatCompactAge(newest), formatCompactAge(oldest)])]
  return ages[0] ? 'Object checks ' + ages.join('–') + ' ago' : ''
}

export function PreviewDetails({ row, plans }: { row: SveltosMatch; plans: Plans }) {
  const { plan, label, rank } = outline(row, plans, true)
  const tone = rank < 2 ? 'text-warning-text' : 'text-theme-text-primary'
  const summary = [label, evaluated([row])].filter(Boolean).join(' · ')
  return plan ? <Disclosure mountLazily summaryClassName={tone} summary={summary}><Objects plan={plan} /></Disclosure> :
    summary ? <p className={tone}>{summary}</p> : null
}

function clusterName({ target }: SveltosResult) {
  return [target.namespace, target.name].join('/')
}

function clusterId(row: SveltosResult) {
  return row.target.kind + '/' + clusterName(row)
}

export function DryRunOverview({ rows, plans, onNavigate }: {
  rows: SveltosResult[]
  plans: Plans
  onNavigate?: (ref: ResourceRef) => void
}) {
  // Clusters rather than plans, so a refresh that changes a plan keeps its group open.
  const [expanded, setExpanded] = useState<string[]>([])
  const indexed = new Map<string, SveltosResult[]>()
  for (const row of naturalSort(rows, clusterName)) {
    const { state, plan, leavePolicies, previousMode } = row.preview ?? {}
    const key = [state, plan, summaryOutcome(row), !!previousMode, !!row.outsideMatch, !!leavePolicies].join('/')
    const group = indexed.get(key)
    if (group) group.push(row)
    else indexed.set(key, [row])
  }
  const groups = Array.from(indexed.values(), members => {
    const first = members[0]
    const { label, rank, plan } = outline(first, plans)
    const ids = members.map(clusterId)
    const departure = first.outsideMatch ? 'No longer matched · ' : ''
    const policy = first.preview?.leavePolicies ? 'Keeps resources still in the profile · ' : ''
    return { members, ids, rank, plan, label: [departure + policy + label, evaluated(members)].filter(Boolean).join(' · ') }
  }).sort((a, b) => a.rank - b.rank || b.members.length - a.members.length)
  const deletes = groups.reduce((n, g) => n + (g.plan?.counts.Delete ? g.members.length : 0), 0)

  return <div className="space-y-2 text-sm">
    {deletes > 0 && <p className="font-medium text-warning-text">{deletes === 1 ? '1 cluster reports' : deletes + ' clusters report'} deletes</p>}
    {groups.some(g => g.plan) && <p>Groups share actions on the same objects. Diffs can vary.</p>}
    {groups.some(g => g.plan && !g.plan.objects) && <p>Some object lists are only available in the cluster reports.</p>}
    <SveltosList items={groups} placeholder="Search groups by cluster or action"
      search={g => [g.label, ...g.members.map(clusterName), ...(g.plan?.objects?.map(o => o.kind + ' ' + o.name) ?? [])].join(' ')}>
      {page => page.map(({ ids, members, label, rank, plan }) => {
        const first = members[0]
        const summary = members.length === 1 ? first.target.kind + ' ' + clusterName(first) + ' · ' + label : `${members.length} clusters · ${label}`
        const tone = rank < 2 ? 'text-warning-text' : 'text-theme-text-primary'
        if (members.length === 1 && !plan && !first.preview?.report && !first.reason && !first.rolloutNote) {
          return <p key={ids[0]} className={tone}>{summary}</p>
        }
        return <Disclosure key={ids[0]} mountLazily open={ids.some(id => expanded.includes(id))}
          onOpenChange={show => setExpanded(current => show ? [...current, ids[0]] : current.filter(id => !ids.includes(id)))}
          summaryClassName={tone} summary={summary}>
          <SveltosList items={members} placeholder="Search clusters" search={clusterName}>
            {clusters => <div className="flex flex-wrap gap-x-3 gap-y-1 py-2">
              {clusters.map(row => {
                const name = clusterName(row)
                const label = row.target.kind + ' ' + name
                return <span key={label} className="break-all">{row.preview?.report
                  ? <ResourceLink group={SVELTOS_CONFIG_GROUP} kind="ClusterReport" namespace={row.target.namespace} name={row.preview.report}
                      title={`Open dry-run report for ${label}`} label={label} onNavigate={onNavigate} />
                  : label}
                  {row.reason && <> · {controllerText(row.reason)}</>}
                  {row.rolloutNote && <> · {controllerText(row.rolloutNote)}</>}
                </span>
              })}
            </div>}
          </SveltosList>
          {plan && <Objects plan={plan} />}
        </Disclosure>
      })}
    </SveltosList>
  </div>
}
