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

// What Sveltos recorded per feature, not a delivery verdict: that also depends
// on conflicts and rollout position, which pkg/sveltos decides.
function getSummaryFeatures(summary: any): string {
  // While a dry run evaluates, Sveltos records its features as Failed or Provisioning.
  if (summary.spec?.clusterProfileSpec?.syncMode === 'DryRun') return 'Dry run'
  const features: any[] = summary.status?.featureSummaries ?? []
  return features.map(feature => {
    const status = feature.status === 'FailedNonRetriable' ? 'Failed' : feature.status
    return `${feature.featureID}: ${status || 'Not reported'}`
  }).join(', ') || '-'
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
