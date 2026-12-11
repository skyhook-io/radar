import { isGitOpsCountGroup, SVELTOS_CAPI_GROUP, SVELTOS_CLUSTER_GROUP, SVELTOS_CONFIG_GROUP } from '@skyhook-io/k8s-ui'

const FLUX_SOURCES = 'source.toolkit.fluxcd.io'

// Argo CD and Flux row kinds, plus the Flux sources whose URLs the rows show.
const ROW_KINDS: Record<string, string> = {
  Application: 'argoproj.io',
  ApplicationSet: 'argoproj.io',
  Kustomization: 'kustomize.toolkit.fluxcd.io',
  HelmRelease: 'helm.toolkit.fluxcd.io',
  GitRepository: FLUX_SOURCES,
  HelmRepository: FLUX_SOURCES,
  OCIRepository: FLUX_SOURCES,
  Bucket: FLUX_SOURCES,
}

// Sveltos kinds whose changes invalidate /api/sveltos/overview, /profiles/..., and /clusters/....
const SVELTOS_DELIVERY_KINDS = new Set([
  'ClusterProfile',
  'Profile',
  'ClusterSummary',
  'ClusterConfiguration',
  'ClusterReport',
])

/** Whether a resource change can alter an Argo CD or Flux row in ['gitops-rows-main', …]. */
export function changesGitOpsRow(kind: string, group: string | undefined): boolean {
  return ROW_KINDS[kind] !== undefined && ROW_KINDS[kind] === group
}

/** Whether a resource change can alter Sveltos delivery queries (['sveltos', 'overview'] / ['sveltos', 'profile'] / ['sveltos', 'cluster']). */
export function changesSveltosDelivery(kind: string, group: string | undefined): boolean {
  return (group === SVELTOS_CONFIG_GROUP && SVELTOS_DELIVERY_KINDS.has(kind)) ||
    (group === SVELTOS_CLUSTER_GROUP && kind === 'SveltosCluster')
}

/** Whether a resource event is for a Cluster API Cluster (which shares the plural "clusters" with unrelated CRDs like CNPG). */
export function isCAPIClusterEvent(kind: string, group: string | undefined): boolean {
  return group === SVELTOS_CAPI_GROUP && kind === 'Cluster'
}

/** Whether a resource change can alter Sveltos cluster detail (['sveltos', 'cluster']), including CAPI Cluster add/delete and label or pause changes. */
export function changesSveltosClusterDetail(
  kind: string,
  group: string | undefined,
  operation: string,
  notifySSE?: boolean,
): boolean {
  if (changesSveltosDelivery(kind, group)) return true
  if (isCAPIClusterEvent(kind, group)) {
    return operation === 'add' || operation === 'delete' || Boolean(notifySSE)
  }
  return false
}

/**
 * What a resource change makes stale in the GitOps views: Argo/Flux rows,
 * Sveltos overview/profile queries, Sveltos cluster detail, and on an add or
 * delete the totals. A status update never changes a total.
 */
export function gitopsTableChange(
  kind: string,
  group: string | undefined,
  operation: string,
  notifySSE?: boolean,
): { rows: boolean; sveltos: boolean; sveltosCluster: boolean; counts: boolean } {
  const sveltos = changesSveltosDelivery(kind, group)
  return {
    rows: changesGitOpsRow(kind, group),
    sveltos,
    sveltosCluster: sveltos || changesSveltosClusterDetail(kind, group, operation, notifySSE),
    counts: (operation === 'add' || operation === 'delete') && (
      isGitOpsCountGroup(group) || (group === SVELTOS_CONFIG_GROUP && (kind === 'ClusterProfile' || kind === 'Profile'))
    ),
  }
}
