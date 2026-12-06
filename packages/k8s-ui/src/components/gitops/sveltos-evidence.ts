import type { ResourceCoverage } from '../../types/resource-coverage'
import { apiVersionToGroup } from '../../utils/navigation'
import {
  SVELTOS_CLUSTER_GROUP, SVELTOS_CONFIG_GROUP, SVELTOS_DRY_RUN_MESSAGE,
  namespaceWasRead, sveltosConfiguredFeatures, sveltosFeatureFailed, sveltosRolloutPosition, sveltosTargetKey,
  type SveltosClusterRef, type SveltosClusterSummary, type SveltosProfile,
} from './sveltos'
import { readSveltosAppliedGroups, type SveltosAppliedGroup, type SveltosClusterConfiguration } from './sveltos-clusters'

/** A source the host read, or why it couldn't. */
export interface SveltosEvidenceSource<T> {
  index?: T
  loading?: boolean
  /** Why the read failed or was not attempted, in words for the user. */
  unavailable?: string
}

/**
 * One target's view of a list read. A read can cover some namespaces and not
 * others, so whether a target's record is missing or unread is decided per
 * target: a record found is shown even from a partial read.
 */
export function sveltosEvidenceSource<T>(
  read: { coverage?: ResourceCoverage; loading: boolean; error?: string },
  index: T | undefined, target: SveltosClusterRef, plural: string, found: boolean | undefined,
): SveltosEvidenceSource<T> {
  if (found) return { index }
  if (read.loading) return { loading: true }
  if (read.error) return { unavailable: read.error }
  if (!namespaceWasRead(read.coverage, target.namespace)) return { unavailable: `Radar couldn't verify ${plural} in ${target.namespace}.` }
  return { index }
}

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

export type SveltosPlanSource = ReturnType<typeof sveltosConfiguredFeatures>[number]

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
  previous: boolean
  failed: SveltosPlanSource[]
}

const UNCHANGED = new Set(['No Action'])

function planMessage(message: string | undefined): Pick<SveltosPlanEntry, 'diff' | 'note' | 'withheld'> {
  if (!message) return {}
  if (message === SVELTOS_SECRET_DIFF_WITHHELD) return { withheld: 'secret' }
  if (message === SVELTOS_VALUES_DIFF_WITHHELD) return { withheld: 'values' }
  if (message.trimStart().startsWith('--- ')) return { diff: message }
  return { note: message }
}

export function readSveltosPlan(
  profile: SveltosProfile, report: SveltosClusterReport | undefined, target?: SveltosClusterRef, summary?: SveltosClusterSummary,
): SveltosPlan {
  const configured = sveltosConfiguredFeatures(profile.spec)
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
  const entries = Object.values(bySource).flat()
  const previous = entries.length > 0 && !!target && sveltosRolloutPosition(profile, target, summary) === 'previous'
  const failed = sveltosConfiguredFeatures(summary?.spec?.clusterProfileSpec ?? profile.spec).filter(source =>
    summary?.status?.featureSummaries?.some(feature =>
      feature.featureID === source && sveltosFeatureFailed(feature) && feature.failureMessage !== SVELTOS_DRY_RUN_MESSAGE))
  return {
    pending: configured.filter(source => bySource[source].length === 0),
    entries,
    changes: entries.filter(entry => !UNCHANGED.has(entry.action)).length,
    previous,
    failed,
  }
}

const ACTION_LABELS: Record<string, string> = {
  Create: 'create', Install: 'install', Update: 'update', 'Update Values': 'values update', Upgrade: 'upgrade',
  Delete: 'delete', Conflict: 'conflict', Error: 'error',
}

// "2 installs · 1 update · 1 conflict" for the changes a plan holds.
export function sveltosPlanSummary(plan: SveltosPlan): string {
  const counts = new Map<string, number>()
  for (const entry of plan.entries) {
    if (UNCHANGED.has(entry.action)) continue
    const label = Object.hasOwn(ACTION_LABELS, entry.action) ? ACTION_LABELS[entry.action] : 'unrecognized action'
    counts.set(label, (counts.get(label) ?? 0) + 1)
  }
  const actions = [...counts].map(([label, count]) => `${count} ${count === 1 ? label : label + 's'}`)
  return [
    (plan.pending.length > 0 || plan.entries.length === 0) && 'Plan pending',
    plan.entries.length > 0 && actions.length === 0 && 'No changes reported',
    ...actions,
    plan.previous && 'Computed for the previous profile spec',
    plan.failed.length > 0 && `Plan may be partial (${plan.failed.join(' and ')} failed)`,
  ].filter(Boolean).join(' · ')
}

// Group targets whose recorded entries and plan qualifications match.
export function groupSveltosPlans<T>(items: readonly { target: T; plan: SveltosPlan }[]): { plan: SveltosPlan; targets: T[] }[] {
  const groups = new Map<string, { plan: SveltosPlan; targets: T[] }>()
  for (const { target, plan } of items) {
    const signature = JSON.stringify([plan.pending, plan.entries, plan.previous, plan.failed])
    const group = groups.get(signature)
    if (group) group.targets.push(target)
    else groups.set(signature, { plan, targets: [target] })
  }
  return [...groups.values()].sort((a, b) => b.targets.length - a.targets.length)
}

