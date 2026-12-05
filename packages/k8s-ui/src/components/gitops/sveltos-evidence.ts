import { apiVersionToGroup } from '../../utils/navigation'
import {
  SVELTOS_CLUSTER_GROUP, SVELTOS_CONFIG_GROUP, sveltosTargetKey,
  type SveltosClusterRef, type SveltosProfile,
} from './sveltos'
import { readSveltosAppliedGroups, type SveltosAppliedGroup, type SveltosClusterConfiguration } from './sveltos-clusters'

// Radar's server replaces these ClusterReport messages (pkg/k8score/sveltos_redact.go).
export const SVELTOS_SECRET_DIFF_WITHHELD = 'Radar withheld this diff: it holds the contents of a Secret.'
export const SVELTOS_VALUES_DIFF_WITHHELD = 'Radar withheld this values diff: rendered Helm values can include data read from Secrets.'

interface SveltosObjectMeta {
  name: string
  namespace?: string
  uid?: string
  labels?: Record<string, string>
  ownerReferences?: { apiVersion: string; kind: string; name: string; uid: string }[]
}

type SveltosReportAction = 'No Action' | 'Create' | 'Update' | 'Delete' | 'Conflict' | 'Error' | 'Install' | 'Upgrade' | 'Update Values' | string

interface SveltosResourceReport {
  resource: { group?: string; version?: string; kind: string; namespace?: string; name: string }
  action?: SveltosReportAction
  message?: string
}

export interface SveltosClusterReport {
  apiVersion: string
  kind: 'ClusterReport'
  metadata: SveltosObjectMeta
  spec?: { clusterName: string; clusterNamespace: string }
  status?: {
    releaseReports?: { chartName: string; releaseNamespace: string; chartVersion?: string; action?: SveltosReportAction; message?: string }[]
    resourceReports?: SveltosResourceReport[]
    kustomizeResourceReports?: SveltosResourceReport[]
    helmResourceReports?: SveltosResourceReport[]
  }
}

export function indexSveltosConfigurations(items: readonly SveltosClusterConfiguration[]): Map<string, SveltosClusterConfiguration> {
  const byTarget = new Map<string, SveltosClusterConfiguration>()
  for (const item of items) {
    if (item.kind !== 'ClusterConfiguration' || apiVersionToGroup(item.apiVersion) !== SVELTOS_CONFIG_GROUP) continue
    const labels = item.metadata.labels ?? {}
    const ref = clusterRef(item.metadata.namespace, labels['projectsveltos.io/cluster-name'], labels['projectsveltos.io/cluster-type'])
    if (ref) byTarget.set(sveltosTargetKey(ref), item)
  }
  return byTarget
}

// What one profile applied to a cluster, as Sveltos recorded it.
export function readSveltosApplied(configuration: SveltosClusterConfiguration | undefined, profile: SveltosProfile): SveltosAppliedGroup | undefined {
  if (!configuration) return undefined
  const namespace = profile.kind === 'Profile' ? profile.metadata.namespace ?? '' : ''
  return readSveltosAppliedGroups(configuration).find(group =>
    group.kind === profile.kind && group.name === profile.metadata.name && group.namespace === namespace)
}

function clusterRef(namespace: string | undefined, name: string | undefined, type: string | undefined): SveltosClusterRef | undefined {
  if (!namespace || !name) return undefined
  if (type === 'Capi') return { apiVersion: 'cluster.x-k8s.io/v1beta1', kind: 'Cluster', namespace, name }
  if (type === 'Sveltos') return { apiVersion: SVELTOS_CLUSTER_GROUP + '/v1beta1', kind: 'SveltosCluster', namespace, name }
}

// Reports keyed by owning profile UID, then target, so a profile deleted and
// recreated under the same name never inherits the old plan.
export function indexSveltosReports(items: readonly SveltosClusterReport[]): Map<string, Map<string, SveltosClusterReport>> {
  const byOwner = new Map<string, Map<string, SveltosClusterReport>>()
  for (const item of items) {
    if (item.kind !== 'ClusterReport' || apiVersionToGroup(item.apiVersion) !== SVELTOS_CONFIG_GROUP) continue
    const ref = clusterRef(item.spec?.clusterNamespace, item.spec?.clusterName, item.metadata.labels?.['projectsveltos.io/cluster-type'])
    if (!ref) continue
    for (const owner of item.metadata.ownerReferences ?? []) {
      if (apiVersionToGroup(owner.apiVersion) !== SVELTOS_CONFIG_GROUP || (owner.kind !== 'ClusterProfile' && owner.kind !== 'Profile')) continue
      const reports = byOwner.get(owner.uid) ?? new Map<string, SveltosClusterReport>()
      reports.set(sveltosTargetKey(ref), item)
      byOwner.set(owner.uid, reports)
    }
  }
  return byOwner
}

export type SveltosPlanSource = 'Helm' | 'Resources' | 'Kustomize'

export interface SveltosPlanEntry {
  source: SveltosPlanSource
  action: string
  kind: string
  namespace?: string
  name: string
  version?: string
  diff?: string
  note?: string
  withheld?: 'secret' | 'values'
}

export interface SveltosPlan {
  // pending: Sveltos created the report but hasn't written every configured
  // feature's part yet, so a missing entry is not "no change".
  pending: SveltosPlanSource[]
  entries: SveltosPlanEntry[]
  changes: number
}

const UNCHANGED = new Set(['No Action'])

function planMessage(message: string | undefined): Pick<SveltosPlanEntry, 'diff' | 'note' | 'withheld'> {
  if (!message) return {}
  if (message === SVELTOS_SECRET_DIFF_WITHHELD) return { withheld: 'secret' }
  if (message === SVELTOS_VALUES_DIFF_WITHHELD) return { withheld: 'values' }
  if (message.trimStart().startsWith('--- ')) return { diff: message }
  return { note: message }
}

export function readSveltosPlan(profile: SveltosProfile, report: SveltosClusterReport | undefined): SveltosPlan {
  const spec = profile.spec
  const configured: [SveltosPlanSource, boolean][] = [
    ['Helm', !!spec?.helmCharts?.length],
    ['Resources', !!spec?.policyRefs?.length],
    ['Kustomize', !!spec?.kustomizationRefs?.length],
  ]
  const status = report?.status
  const resources = (source: SveltosPlanSource, items: SveltosResourceReport[] | undefined) => (items ?? []).map((item): SveltosPlanEntry => ({
    source, action: item.action ?? 'Unknown', kind: item.resource.kind, namespace: item.resource.namespace, name: item.resource.name,
    ...planMessage(item.message),
  }))
  const helm = [
    ...(status?.releaseReports ?? []).map((release): SveltosPlanEntry => ({
      source: 'Helm', action: release.action ?? 'Unknown', kind: 'Helm release', namespace: release.releaseNamespace,
      name: release.chartName, version: release.chartVersion, ...planMessage(release.message),
    })),
    ...resources('Helm', status?.helmResourceReports),
  ]
  const bySource: Record<SveltosPlanSource, SveltosPlanEntry[]> = {
    Helm: helm,
    Resources: resources('Resources', status?.resourceReports),
    Kustomize: resources('Kustomize', status?.kustomizeResourceReports),
  }
  const entries = configured.flatMap(([source, on]) => on ? bySource[source] : [])
  return {
    pending: configured.filter(([source, on]) => on && bySource[source].length === 0).map(([source]) => source),
    entries,
    changes: entries.filter(entry => !UNCHANGED.has(entry.action)).length,
  }
}

const ACTION_LABELS: Record<string, string> = {
  Create: 'create', Install: 'install', Update: 'update', 'Update Values': 'values update', Upgrade: 'upgrade',
  Delete: 'delete', Conflict: 'conflict', Error: 'error',
}

// "2 installs · 1 update · 1 conflict" for the changes a plan holds.
export function sveltosPlanSummary(plan: SveltosPlan): string {
  if (plan.pending.length) return 'Plan pending'
  const counts = new Map<string, number>()
  for (const entry of plan.entries) {
    const label = ACTION_LABELS[entry.action]
    if (label) counts.set(label, (counts.get(label) ?? 0) + 1)
  }
  if (counts.size === 0) return plan.entries.length ? 'No changes' : 'Plan pending'
  return [...counts].map(([label, count]) => `${count} ${count === 1 ? label : label === 'values update' ? 'values updates' : label + 's'}`).join(' · ')
}

// Targets whose plans are identical, so a fleet-wide dry run reads as "same
// plan on 48 clusters, differs on 2" rather than 50 rows to open.
export function groupSveltosPlans<T>(items: readonly { target: T; plan: SveltosPlan }[]): { plan: SveltosPlan; targets: T[] }[] {
  const groups = new Map<string, { plan: SveltosPlan; targets: T[] }>()
  for (const { target, plan } of items) {
    const signature = JSON.stringify([plan.pending, plan.entries])
    const group = groups.get(signature)
    if (group) group.targets.push(target)
    else groups.set(signature, { plan, targets: [target] })
  }
  return [...groups.values()].sort((a, b) => b.targets.length - a.targets.length)
}

