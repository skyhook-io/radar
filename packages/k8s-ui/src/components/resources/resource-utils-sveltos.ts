import { isApiGroup } from './resource-primitives'

export const SVELTOS_CLUSTER_GROUP = 'lib.projectsveltos.io'
export const SVELTOS_CONFIG_GROUP = 'config.projectsveltos.io'
export const SVELTOS_PAUSE_ANNOTATION = 'profile.projectsveltos.io/paused'

export function managedClusterPaused(data: any): boolean {
  return data.spec?.paused === true || (data.kind === 'Cluster' && 'cluster.x-k8s.io/paused' in (data.metadata.annotations ?? {}))
}

export function syncModeLabel(mode?: string): string {
  switch (mode) {
    case 'ContinuousWithDriftDetection': return 'Continuous, with drift detection'
    case 'OneTime': return 'One-time'
    case 'DryRun': return 'Dry run'
    default: return mode || 'Continuous'
  }
}

function getProfileReconciliation(profile: any): string {
  const requested = SVELTOS_PAUSE_ANNOTATION in (profile.metadata?.annotations ?? {})
  if (!profile.status?.reconciliationSuspended) {
    if (requested) return 'Pause requested'
    return profile.status && Object.keys(profile.status).length ? 'Active' : 'Not reported'
  }
  const reason = profile.status.suspensionReason
  if (reason !== 'ClusterProfile is paused' && reason !== 'Profile is paused') return 'Suspended'
  return requested ? 'Paused' : 'Resume requested'
}

// Sveltos reports a dry run as a failure carrying this message.
const DRY_RUN_MESSAGE = 'mode is DryRun. Nothing is reconciled'

// Mirrors featureStatus in pkg/sveltos/feature.go, so a row agrees with its drawer.
function getFeatureStatus(feature: any, dryRun: boolean): string {
  const { status, failureMessage, consecutiveFailures } = feature
  const failed = status === 'Failed' || status === 'FailedNonRetriable'
  if (dryRun && failureMessage === DRY_RUN_MESSAGE && (failed || status === 'Provisioning')) return 'Dry run'
  if (status === 'Provisioning' && failureMessage && (dryRun || consecutiveFailures > 0)) return 'Failed · retrying'
  if (dryRun && status === 'Provisioning') return 'Dry run'
  if (status === 'FailedNonRetriable') return 'Failed · non-retriable'
  return status || 'Not reported'
}

function getSummaryFeatures(summary: any): string {
  const profile = summary.spec?.clusterProfileSpec
  const dryRun = profile?.syncMode === 'DryRun'
  const features = new Map<string, string>()
  for (const feature of summary.status?.featureSummaries ?? []) {
    if (feature?.featureID) features.set(feature.featureID, getFeatureStatus(feature, dryRun))
  }
  for (const [field, id] of Object.entries({ 'policyRefs': 'Resources', 'helmCharts': 'Helm', 'kustomizationRefs': 'Kustomize' })) {
    if (profile?.[field]?.length && !features.has(id)) features.set(id, 'Not reported')
  }
  // The cell can be cut short, so a failure comes first.
  return Array.from(features)
    .sort(([, a], [, b]) => Number(b.startsWith('Failed')) - Number(a.startsWith('Failed')))
    .map(([id, state]) => `${id}: ${state}`).join(', ') || '-'
}

export function summaryOwner(summary: any) {
  return summary.metadata?.ownerReferences?.find((ref: any) =>
    isApiGroup(ref.apiVersion, SVELTOS_CONFIG_GROUP) && (ref.kind === 'ClusterProfile' || ref.kind === 'Profile'))
}

/** Undefined when the resource or column isn't one of Radar's Sveltos columns. */
export function getSveltosColumnValue(resource: any, column: string): string | undefined {
  if (column === 'sveltosLabels' && isApiGroup(resource?.apiVersion, SVELTOS_CLUSTER_GROUP)) {
    return resource.spec?.classifierLabels?.map(({ key, value }: { key: string; value: string }) => `${key}=${value}`).join(', ') || '-'
  }
  if (!column.startsWith('sveltos') || !isApiGroup(resource?.apiVersion, SVELTOS_CONFIG_GROUP)) return undefined
  switch (column) {
    case 'sveltosSyncMode': return syncModeLabel(resource.spec?.syncMode)
    // Sveltos can omit the list both when nothing matches and before it has evaluated the profile.
    case 'sveltosClusters':
      if (resource.status?.matchingClusters == null && (resource.status?.reconciliationSuspended || SVELTOS_PAUSE_ANNOTATION in (resource.metadata?.annotations ?? {}))) {
        return 'Not evaluated'
      }
      return String(resource.status?.matchingClusters?.length ?? '-')
    case 'sveltosReconciliation': return getProfileReconciliation(resource)
    case 'sveltosResult': return dryRun(resource).result
    case 'sveltosProfile': return summaryOwner(resource)?.name ?? '-'
    case 'sveltosCluster': return [resource.spec?.clusterNamespace, resource.spec?.clusterName].filter(Boolean).join('/') || '-'
    case 'sveltosFeatures': return getSummaryFeatures(resource)
    default: return undefined
  }
}

export function configurationName(type: string, cluster: string) {
  return `${type.toLowerCase()}--${cluster}`
}

export function reportName(owner: { kind: string; name: string }, type: string, cluster: string) {
  return `${owner.kind === 'Profile' ? 'p--' : ''}${owner.name}--${configurationName(type, cluster)}`
}

export interface ReportEntry {
  action: string
  message?: string
  resource?: { kind: string; group: string; namespace?: string; name: string }
  chartName?: string
  releaseNamespace?: string
  chartVersion?: string
}

const actions = ['Error', 'Conflict', 'Delete', 'Upgrade', 'Update Values', 'Update', 'Install', 'Create', 'No Action']

export function hasDiff(row: ReportEntry) {
  return row.message && (row.action === 'Update' || row.action === 'Update Values')
}

export function reportCounts(counts: Map<string, number>) {
  const priority = (action: string) => actions.includes(action) ? actions.indexOf(action) : actions.length
  const parts = [...counts.keys()].sort((a, b) => priority(a) - priority(b)).map(action => {
    const count = counts.get(action)!
    if (action === 'No Action') return `${count} unchanged`
    const label = action === 'Update Values' ? 'values update' : action.toLowerCase()
    return `${count} ${label}${count > 1 ? 's' : ''}`
  })
  const result = parts.join(' · ') || 'No results reported'
  return { priority, parts, result }
}

export function dryRun(data: any) {
  const status = data.status
  const groups: [string, ReportEntry[]][] = [
    ['Helm releases', status?.releaseReports ?? []], ['Manifests', status?.resourceReports ?? []],
    ['Kustomize', status?.kustomizeResourceReports ?? []], ['Helm resources', status?.helmResourceReports ?? []],
  ]
  const counts = new Map<string, number>()
  let diffs = 0
  for (const [, items] of groups) {
    for (const row of items) {
      const action = row.action || 'Unknown'
      counts.set(action, (counts.get(action) ?? 0) + 1)
      if (row.action === 'Update' && row.message) diffs++
    }
  }
  const { priority, parts, result } = reportCounts(counts)
  const severity: 'error' | 'warning' | 'neutral' = counts.has('Error') ? 'error' : counts.has('Conflict') ? 'warning' : 'neutral'
  const compact = parts.length > 3 ? `${parts.slice(0, 2).join(' · ')} · +${parts.length - 2} more` : result
  const state = !counts.size ? 'Not reported' : severity !== 'neutral' ? parts[0]
    : counts.size === 1 && counts.has('No Action') ? 'No changes' : 'Changes planned'
  return {
    groups: groups.filter(([, items]) => items.length), diffs, priority, severity, state, compact, result,
  }
}

export const dryRunDeletion = 'This profile is in dry run. Deletion can wait until you switch it to Continuous, and can then remove installed resources. Switching before you delete can deploy pending changes.'
