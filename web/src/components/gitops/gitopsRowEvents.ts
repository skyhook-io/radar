import type { InfiniteData } from '@tanstack/react-query'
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

/** Whether a resource event is for a Sveltos Set or ClusterSet. */
export function isSveltosSetEvent(kind: string, group: string | undefined): boolean {
  return group === SVELTOS_CLUSTER_GROUP && (kind === 'Set' || kind === 'ClusterSet')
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

/** Whether a resource change can alter open Sveltos targeting explanation queries. */
export function changesSveltosTargeting(
  kind: string,
  group: string | undefined,
  operation: string,
  notifySSE?: boolean,
): boolean {
  return isSveltosSetEvent(kind, group) || changesSveltosClusterDetail(kind, group, operation, notifySSE)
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
  notifySSE?: boolean,
): {
  rows: boolean
  sveltos: boolean
  sveltosCluster: boolean
  sveltosTargeting: boolean
  sveltosCandidates: boolean
  counts: boolean
} {
  const sveltos = changesSveltosDelivery(kind, group)
  const sveltosCluster = sveltos || changesSveltosClusterDetail(kind, group, operation, notifySSE)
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

export const SVELTOS_PROFILE_INVALIDATION_KEYS: readonly (readonly string[])[] = [
  ['sveltos', 'profile'],
  ['sveltos', 'profile-evidence'],
  ['sveltos', 'profile-plan-overview'],
  ['sveltos', 'profile-explain'],
  ['sveltos', 'profile-explain-candidates'],
]

export const SVELTOS_CLUSTER_INVALIDATION_KEYS: readonly (readonly string[])[] = [
  ['sveltos', 'cluster'],
  ['sveltos', 'cluster-applied'],
  ['sveltos', 'cluster-non-targeting'],
  ['sveltos', 'profile-explain'],
]

export const SVELTOS_TARGETING_INVALIDATION_KEYS: readonly (readonly string[])[] = [
  ['sveltos', 'profile-explain'],
  ['sveltos', 'cluster-non-targeting'],
]

export const SVELTOS_CANDIDATES_INVALIDATION_KEYS: readonly (readonly string[])[] = [
  ['sveltos', 'profile-explain-candidates'],
]

type QueryInvalidator = {
  invalidateQueries: (opts: { queryKey: readonly unknown[] }) => unknown
  setQueriesData?: <T>(
    filters: { queryKey: readonly unknown[] },
    updater: (old: T | undefined) => T | undefined,
  ) => unknown
}

function trimFirstPageIfSupported(invalidator: QueryInvalidator, queryKey: readonly unknown[]) {
  invalidator.setQueriesData?.<InfiniteData<unknown>>({ queryKey }, data =>
    data && data.pages.length > 1
      ? { pages: data.pages.slice(0, 1), pageParams: data.pageParams.slice(0, 1) }
      : data,
  )
}

export function invalidateSveltosProfileQueries(invalidator: QueryInvalidator) {
  trimFirstPageIfSupported(invalidator, ['sveltos', 'profile'])
  for (const queryKey of SVELTOS_PROFILE_INVALIDATION_KEYS) {
    invalidator.invalidateQueries({ queryKey })
  }
}

export function invalidateSveltosClusterQueries(invalidator: QueryInvalidator) {
  for (const queryKey of SVELTOS_CLUSTER_INVALIDATION_KEYS) {
    invalidator.invalidateQueries({ queryKey })
  }
}

export function invalidateSveltosQueries(
  invalidator: QueryInvalidator,
  flags: { profile?: boolean; cluster?: boolean; targeting?: boolean; candidates?: boolean },
) {
  const keys = new Map<string, readonly string[]>()
  const add = (list: readonly (readonly string[])[]) => {
    for (const key of list) {
      keys.set(key.join('\0'), key)
    }
  }
  if (flags.profile) {
    trimFirstPageIfSupported(invalidator, ['sveltos', 'profile'])
    add([
      ['sveltos', 'profile'],
      ['sveltos', 'profile-evidence'],
      ['sveltos', 'profile-plan-overview'],
    ])
  }
  if (flags.cluster) {
    add([
      ['sveltos', 'cluster'],
      ['sveltos', 'cluster-applied'],
    ])
  }
  if (flags.targeting) {
    add(SVELTOS_TARGETING_INVALIDATION_KEYS)
  }
  if (flags.candidates) {
    add(SVELTOS_CANDIDATES_INVALIDATION_KEYS)
  }
  for (const queryKey of keys.values()) {
    invalidator.invalidateQueries({ queryKey })
  }
}
