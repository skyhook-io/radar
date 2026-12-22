import { isApiGroup } from './resource-utils-cnpg'

const SVELTOS_CONFIG_GROUP = 'config.projectsveltos.io'
const PAUSE_ANNOTATION = 'profile.projectsveltos.io/paused'

// Mirrors SveltosProfilePauseState in pkg/gitops/sveltos.go.
function getProfileReconciliation(profile: any): string {
  const requested = PAUSE_ANNOTATION in (profile.metadata?.annotations ?? {})
  if (!profile.status?.reconciliationSuspended) return requested ? 'Pause requested' : 'Active'
  const reason = profile.status.suspensionReason
  if (reason !== 'ClusterProfile is paused' && reason !== 'Profile is paused') return 'Suspended'
  return requested ? 'Paused' : 'Resume requested'
}

// Sveltos reports a dry run as a failure carrying this message.
const DRY_RUN_MESSAGE = 'mode is DryRun. Nothing is reconciled'

// Mirrors EffectiveFeatureState in pkg/sveltos/feature.go, so a row agrees with its drawer.
function getFeatureStatus(feature: any, dryRun: boolean): string {
  const { status, failureMessage, consecutiveFailures } = feature
  const failed = status === 'Failed' || status === 'FailedNonRetriable'
  if (dryRun && failureMessage === DRY_RUN_MESSAGE && (failed || status === 'Provisioning')) return 'Dry run'
  if (status === 'Provisioning' && failureMessage && consecutiveFailures > 0) return 'Failed · retrying'
  if (dryRun && status === 'Provisioning') return 'Dry run'
  return failed ? 'Failed' : status || 'Not reported'
}

function getSummaryFeatures(summary: any): string {
  const dryRun = summary.spec?.clusterProfileSpec?.syncMode === 'DryRun'
  const features: any[] = summary.status?.featureSummaries ?? []
  return features.map(feature => `${feature.featureID}: ${getFeatureStatus(feature, dryRun)}`).join(', ') || '-'
}

function getSummaryProfile(summary: any): string {
  const owner = summary.metadata?.ownerReferences?.find((ref: any) =>
    isApiGroup(ref.apiVersion, SVELTOS_CONFIG_GROUP) && (ref.kind === 'ClusterProfile' || ref.kind === 'Profile'))
  return owner?.name ?? '-'
}

/** Undefined when the resource or column isn't one of Radar's Sveltos columns. */
export function getSveltosColumnValue(resource: any, column: string): string | undefined {
  if (!column.startsWith('sveltos') || !isApiGroup(resource?.apiVersion, SVELTOS_CONFIG_GROUP)) return undefined
  switch (column) {
    case 'sveltosSyncMode': return resource.spec?.syncMode || 'Continuous'
    // Sveltos can omit the list both when nothing matches and before it has evaluated the profile.
    case 'sveltosClusters': return String(resource.status?.matchingClusters?.length ?? '-')
    case 'sveltosReconciliation': return getProfileReconciliation(resource)
    case 'sveltosProfile': return getSummaryProfile(resource)
    case 'sveltosCluster': return [resource.spec?.clusterNamespace, resource.spec?.clusterName].filter(Boolean).join('/') || '-'
    case 'sveltosFeatures': return getSummaryFeatures(resource)
    default: return undefined
  }
}
