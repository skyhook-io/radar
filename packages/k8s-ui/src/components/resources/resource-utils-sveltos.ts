import { isApiGroup } from './resource-primitives'

export const SVELTOS_CONFIG_GROUP = 'config.projectsveltos.io'
const PAUSE_ANNOTATION = 'profile.projectsveltos.io/paused'

export function syncModeLabel(mode?: string): string {
  switch (mode) {
    case 'ContinuousWithDriftDetection': return 'Continuous, with drift detection'
    case 'OneTime': return 'One-time'
    case 'DryRun': return 'Dry run'
    default: return mode || 'Continuous'
  }
}

function getProfileReconciliation(profile: any): string {
  const requested = PAUSE_ANNOTATION in (profile.metadata?.annotations ?? {})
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
  if (!column.startsWith('sveltos') || !isApiGroup(resource?.apiVersion, SVELTOS_CONFIG_GROUP)) return undefined
  switch (column) {
    case 'sveltosSyncMode': return syncModeLabel(resource.spec?.syncMode)
    // Sveltos can omit the list both when nothing matches and before it has evaluated the profile.
    case 'sveltosClusters':
      if (resource.status?.matchingClusters == null && (resource.status?.reconciliationSuspended || PAUSE_ANNOTATION in (resource.metadata?.annotations ?? {}))) {
        return 'Not evaluated'
      }
      return String(resource.status?.matchingClusters?.length ?? '-')
    case 'sveltosReconciliation': return getProfileReconciliation(resource)
    case 'sveltosProfile': return summaryOwner(resource)?.name ?? '-'
    case 'sveltosCluster': return [resource.spec?.clusterNamespace, resource.spec?.clusterName].filter(Boolean).join('/') || '-'
    case 'sveltosFeatures': return getSummaryFeatures(resource)
    default: return undefined
  }
}
