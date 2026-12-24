import type { InfiniteData, QueryClient } from '@tanstack/react-query'
import { SVELTOS_CAPI_GROUP, SVELTOS_CLUSTER_GROUP, SVELTOS_CONFIG_GROUP } from '@skyhook-io/k8s-ui'
import { isGitOpsCountGroup } from '@skyhook-io/k8s-ui/components/gitops/gitops-count-group'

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
function changesSveltosDelivery(kind: string, group: string | undefined): boolean {
  return (group === SVELTOS_CONFIG_GROUP && SVELTOS_DELIVERY_KINDS.has(kind)) ||
    (group === SVELTOS_CLUSTER_GROUP && kind === 'SveltosCluster')
}

/** Whether a resource event is for a Cluster API Cluster (which shares the plural "clusters" with unrelated CRDs like CNPG). */
function isCAPIClusterEvent(kind: string, group: string | undefined): boolean {
  return group === SVELTOS_CAPI_GROUP && kind === 'Cluster'
}

/** Whether a resource event is for a Sveltos Set or ClusterSet. */
function isSveltosSetEvent(kind: string, group: string | undefined): boolean {
  return group === SVELTOS_CLUSTER_GROUP && (kind === 'Set' || kind === 'ClusterSet')
}

/** Whether a resource change can alter Sveltos cluster detail (['sveltos', 'cluster']), including CAPI Cluster add/delete and label or pause changes. */
export function changesSveltosClusterDetail(
  kind: string,
  group: string | undefined,
  operation: string,
  displayChanged?: boolean,
): boolean {
  if (changesSveltosDelivery(kind, group)) return true
  if (isCAPIClusterEvent(kind, group)) {
    return operation === 'add' || operation === 'delete' || Boolean(displayChanged)
  }
  return false
}

/** Whether a resource change can alter the explain-candidates picker inventory. */
export function changesSveltosExplainCandidates(
  kind: string,
  group: string | undefined,
  operation: string,
): boolean {
  if (group === SVELTOS_CONFIG_GROUP && (kind === 'ClusterProfile' || kind === 'Profile')) {
    return true
  }
  if (operation !== 'add' && operation !== 'delete') return false
  return (group === SVELTOS_CLUSTER_GROUP && kind === 'SveltosCluster') || isCAPIClusterEvent(kind, group)
}

/**
 * What a resource change makes stale in the GitOps views: Argo/Flux rows,
 * Sveltos overview/profile queries, Sveltos cluster detail, open targeting
 * explanations, explain-candidates pickers, and on an add or delete the totals.
 * A status update never changes a total.
 */
export function gitopsTableChange(
  kind: string,
  group: string | undefined,
  operation: string,
  displayChanged?: boolean,
): {
  rows: boolean
  sveltos: boolean
  sveltosCluster: boolean
  sveltosTargeting: boolean
  sveltosCandidates: boolean
  counts: boolean
} {
  const sveltos = changesSveltosDelivery(kind, group)
  const sveltosCluster = sveltos || changesSveltosClusterDetail(kind, group, operation, displayChanged)
  return {
    rows: changesGitOpsRow(kind, group),
    sveltos,
    sveltosCluster,
    sveltosTargeting: sveltosCluster || isSveltosSetEvent(kind, group),
    sveltosCandidates: changesSveltosExplainCandidates(kind, group, operation),
    counts: (operation === 'add' || operation === 'delete') && (
      isGitOpsCountGroup(group) || (group === SVELTOS_CONFIG_GROUP && (kind === 'ClusterProfile' || kind === 'Profile'))
    ),
  }
}

export function invalidateSveltosQueries(
  invalidator: Pick<QueryClient, 'invalidateQueries'>,
  flags: { overview?: boolean; profile?: boolean; cluster?: boolean; targeting?: boolean; candidates?: boolean },
) {
  const keys: string[][] = []
  if (flags.overview) {
    keys.push(['sveltos', 'overview'])
  }
  if (flags.profile) {
    keys.push(
      ['sveltos', 'profile'],
      ['sveltos', 'profile-evidence'],
      ['sveltos', 'profile-plan-overview'],
    )
  }
  if (flags.cluster) {
    keys.push(
      ['sveltos', 'cluster'],
      ['sveltos', 'cluster-applied'],
    )
  }
  if (flags.targeting) {
    keys.push(['sveltos', 'profile-explain'])
  }
  if (flags.candidates) {
    keys.push(['sveltos', 'profile-explain-candidates'])
  }
  for (const queryKey of keys) {
    if (queryKey[1] === 'overview' || queryKey[1] === 'profile') {
      const hasLoadedPages = (data: unknown) => ((data as InfiniteData<unknown> | undefined)?.pages.length ?? 0) > 1
      invalidator.invalidateQueries({ queryKey, refetchType: 'none', predicate: q => hasLoadedPages(q.state.data) })
      invalidator.invalidateQueries({ queryKey, predicate: q => !hasLoadedPages(q.state.data) })
    } else {
      invalidator.invalidateQueries({ queryKey })
    }
  }
}
