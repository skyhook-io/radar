import { isGitOpsCountGroup, SVELTOS_CONFIG_GROUP } from '@skyhook-io/k8s-ui'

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

// Sveltos kinds whose changes invalidate /api/sveltos/overview and /api/sveltos/profiles/....
const SVELTOS_DELIVERY_KINDS = new Set(['ClusterProfile', 'Profile', 'ClusterSummary'])

/** Whether a resource change can alter an Argo CD or Flux row in ['gitops-rows-main', …]. */
export function changesGitOpsRow(kind: string, group: string | undefined): boolean {
  return ROW_KINDS[kind] !== undefined && ROW_KINDS[kind] === group
}

/** Whether a resource change can alter Sveltos delivery queries (['sveltos', 'overview'] / ['sveltos', 'profile']). */
export function changesSveltosDelivery(kind: string, group: string | undefined): boolean {
  return group === SVELTOS_CONFIG_GROUP && SVELTOS_DELIVERY_KINDS.has(kind)
}

/**
 * What a resource change makes stale in the GitOps views: Argo/Flux rows,
 * Sveltos overview/profile queries, and on an add or delete the totals.
 * A status update never changes a total.
 */
export function gitopsTableChange(
  kind: string,
  group: string | undefined,
  operation: string,
): { rows: boolean; sveltos: boolean; counts: boolean } {
  return {
    rows: changesGitOpsRow(kind, group),
    sveltos: changesSveltosDelivery(kind, group),
    counts: (operation === 'add' || operation === 'delete') && (
      isGitOpsCountGroup(group) || (group === SVELTOS_CONFIG_GROUP && (kind === 'ClusterProfile' || kind === 'Profile'))
    ),
  }
}
