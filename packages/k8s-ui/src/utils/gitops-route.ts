// Routes to the GitOps detail page (in fleet view if the lookup is ambiguous).
//
// Two distinct entry points:
//
//   gitOpsRouteForOwner(owner)
//     For "Managed by <app>" affordances: an ordinary K8s resource carries
//     GitOps ownership labels/annotations and we want to navigate to its
//     owning GitOps CR. Wraps the detect→navigate split: detectGitOpsOwner
//     gives us a typed ref, this helper turns the ref into a URL.
//
//   gitOpsRouteForResource(resource)
//     For "Open in GitOps" affordances on the GitOps CR itself
//     (Application, ApplicationSet, AppProject, Kustomization, HelmRelease).
//     Source CRs (GitRepository/HelmRepository/OCIRepository/Bucket/HelmChart)
//     return null — they're not portal kinds; the standard resource drawer
//     renders them better.
//
// Keep the portal catalog in sync with:
//   - pkg/gitops/tree/graph.go        (Go classifier)
//   - web/src/components/gitops/GitOpsView.tsx isGitOpsDetailRef
// If a kind is added or removed here, update those too.

import {
  SVELTOS_CAPI_GROUP,
  SVELTOS_CLUSTER_GROUP,
  SVELTOS_CONFIG_GROUP,
  resolveSveltosDetailPath,
  sveltosTargetUrlParam,
  type SveltosDetailNavigation,
} from '../components/gitops/sveltos-display'
import type { SveltosDetailRouteTarget } from '../components/gitops/sveltos-host-adapter'
import type { Issue, IssueResourceRef } from '../components/issues/types'
import type { GitOpsOwnerRef } from './gitops-owner'

export interface GitOpsResource {
  apiVersion?: string
  kind?: string
  metadata?: { namespace?: string; name?: string }
}

// gitOpsRouteForOwner turns a detected GitOps owner ref into a navigable URL.
// When the owner namespace is unknown (Argo apps detected only by the bare
// app.kubernetes.io/instance label), routes to the GitOps fleet view so the
// user can locate the app rather than landing on a 404'd detail URL.
export function gitOpsRouteForOwner(owner: GitOpsOwnerRef): string {
  if (owner.tool === 'argocd' && !owner.namespace) {
    return '/gitops'
  }
  return gitOpsDetailUrl(owner.kind, owner.namespace, owner.name)
}

// gitOpsRouteForResource returns the GitOps detail URL for a portal-kind
// resource, or null when the resource isn't itself a GitOps CR that has its
// own detail page. Callers should fall back to the standard resource drawer
// on null.
export function gitOpsRouteForResource(resource: GitOpsResource | null | undefined): string | null {
  if (!resource) return null
  const kind = resource.kind?.toLowerCase()
  const group = apiGroup(resource.apiVersion)
  const ns = resource.metadata?.namespace ?? ''
  const name = resource.metadata?.name ?? ''
  if (!kind || !name) return null

  const plural = portalPluralFor(kind, group, ns)
  if (!plural) return null
  return gitOpsDetailUrl(plural, ns, name, group)
}

function portalPluralFor(kindLower: string, group: string, namespace: string): string | null {
  if (group === SVELTOS_CONFIG_GROUP) {
    if (kindLower === 'clusterprofile') return 'clusterprofiles'
    if (kindLower === 'profile') return 'profiles'
    return null
  }
  if (group === SVELTOS_CLUSTER_GROUP && kindLower === 'sveltoscluster') {
    return namespace ? 'sveltosclusters' : null
  }
  if (group === 'argoproj.io') {
    if (kindLower === 'application') return 'applications'
    if (kindLower === 'applicationset') return 'applicationsets'
    if (kindLower === 'appproject') return 'appprojects'
    return null
  }
  if (group === 'kustomize.toolkit.fluxcd.io' && kindLower === 'kustomization') return 'kustomizations'
  if (group === 'helm.toolkit.fluxcd.io' && kindLower === 'helmrelease') return 'helmreleases'
  return null
}

function apiGroup(apiVersion: string | undefined): string {
  if (!apiVersion) return ''
  const slash = apiVersion.indexOf('/')
  return slash < 0 ? '' : apiVersion.slice(0, slash)
}

function gitOpsDetailUrl(kindPlural: string, namespace: string, name: string, group?: string): string {
  const ns = encodeURIComponent(namespace || '_')
  const search = group === SVELTOS_CONFIG_GROUP || group === SVELTOS_CLUSTER_GROUP
    ? `?apiGroup=${encodeURIComponent(group)}`
    : ''
  return `/gitops/detail/${encodeURIComponent(kindPlural)}/${ns}/${encodeURIComponent(name)}${search}`
}

// gitOpsRouteForKind accepts an exact group when the caller has one. Callers
// such as older Audit findings can omit it and retain the kind-only fallback.
// Persisted timeline lanes may carry an empty placeholder group while explicitly
// reporting that identity was not resolved; those retain the same fallback.
export function gitOpsRouteForKind(
  kind: string,
  namespace: string,
  name: string,
  group?: string,
  identityResolved = group !== undefined,
): string | null {
  if (!kind || !name) return null
  if (identityResolved) {
    const plural = portalPluralFor(kind.toLowerCase(), group ?? '', namespace)
    return plural ? gitOpsDetailUrl(plural, namespace, name, group) : null
  }
  switch (kind) {
    case 'Application':
      return gitOpsDetailUrl('applications', namespace, name)
    case 'ApplicationSet':
      return gitOpsDetailUrl('applicationsets', namespace, name)
    case 'AppProject':
      return gitOpsDetailUrl('appprojects', namespace, name)
    case 'Kustomization':
      return gitOpsDetailUrl('kustomizations', namespace, name)
    case 'HelmRelease':
      return gitOpsDetailUrl('helmreleases', namespace, name)
    default:
      return null
  }
}

function isSveltosTargetRef<T extends IssueResourceRef>(ref: T): ref is T & { kind: 'SveltosCluster' | 'Cluster'; namespace: string } {
  return Boolean(
    ref.namespace &&
    ref.name &&
    ((ref.group === SVELTOS_CLUSTER_GROUP && ref.kind === 'SveltosCluster') ||
      (ref.group === SVELTOS_CAPI_GROUP && ref.kind === 'Cluster')),
  )
}

function isSveltosProfileRef<T extends { group?: string; kind?: string; name?: string }>(ref: T): ref is T & { group: string; kind: 'ClusterProfile' | 'Profile'; name: string } {
  return Boolean(
    ref.name &&
    ref.group === SVELTOS_CONFIG_GROUP &&
    (ref.kind === 'ClusterProfile' || ref.kind === 'Profile'),
  )
}

export function isSveltosDetailRouteTarget(
  target: Pick<SveltosDetailRouteTarget, 'kind' | 'group'> | null | undefined,
): boolean {
  if (!target?.kind) return false
  const kindLower = target.kind.toLowerCase()
  if (target.group === SVELTOS_CONFIG_GROUP) {
    return (
      kindLower === 'clusterprofile' ||
      kindLower === 'clusterprofiles' ||
      kindLower === 'profile' ||
      kindLower === 'profiles'
    )
  }
  if (target.group === SVELTOS_CLUSTER_GROUP) {
    return kindLower === 'sveltoscluster' || kindLower === 'sveltosclusters'
  }
  if (target.group === SVELTOS_CAPI_GROUP) {
    return kindLower === 'cluster' || kindLower === 'clusters'
  }
  if (!target.group) {
    return (
      kindLower === 'clusterprofile' ||
      kindLower === 'clusterprofiles' ||
      kindLower === 'profile' ||
      kindLower === 'profiles' ||
      kindLower === 'sveltoscluster' ||
      kindLower === 'sveltosclusters'
    )
  }
  return false
}

export function gitOpsDetailTargetForOwner(owner: GitOpsOwnerRef): SveltosDetailRouteTarget | null {
  if (owner.tool === 'argocd' && !owner.namespace) {
    return null
  }
  const group =
    owner.tool === 'argocd'
      ? 'argoproj.io'
      : owner.tool === 'fluxcd'
        ? (owner.kind === 'helmreleases'
            ? 'helm.toolkit.fluxcd.io'
            : 'kustomize.toolkit.fluxcd.io')
        : SVELTOS_CONFIG_GROUP
  return {
    kind: owner.kind,
    group,
    namespace: owner.namespace || undefined,
    name: owner.name,
  }
}

export function gitOpsDetailTargetForResource(resource: GitOpsResource | null | undefined): SveltosDetailRouteTarget | null {
  if (!resource) return null
  const kind = resource.kind
  const kindLower = kind?.toLowerCase()
  const group = apiGroup(resource.apiVersion)
  const ns = resource.metadata?.namespace ?? ''
  const name = resource.metadata?.name ?? ''
  if (!kind || !kindLower || !name) return null
  const plural = portalPluralFor(kindLower, group, ns)
  if (!plural) return null
  return {
    kind,
    group: group || undefined,
    namespace: ns || undefined,
    name,
  }
}

export function sveltosDrawerTargetForResource(resource: GitOpsResource | null | undefined): SveltosDetailNavigation | null {
  if (!resource) return null
  const kindLower = resource.kind?.toLowerCase()
  const group = apiGroup(resource.apiVersion)
  const namespace = resource.metadata?.namespace ?? ''
  const name = resource.metadata?.name ?? ''
  if (!kindLower || !name) return null
  if (group === SVELTOS_CONFIG_GROUP && (kindLower === 'clusterprofile' || kindLower === 'profile')) {
    return {
      group,
      kind: kindLower === 'clusterprofile' ? 'ClusterProfile' : 'Profile',
      namespace: namespace || undefined,
      name,
    }
  }
  if (group === SVELTOS_CLUSTER_GROUP && kindLower === 'sveltoscluster' && namespace) {
    return {
      group,
      kind: 'SveltosCluster',
      namespace,
      name,
    }
  }
  return null
}

/**
 * Resolves a structured GitOps detail target for a resource clicked inside a
 * Sveltos issue, pinning `target` when opening a profile for a specific cluster.
 */
export function sveltosIssueGitOpsTarget(
  ref: IssueResourceRef,
  issue?: Pick<Issue, 'group' | 'kind' | 'namespace' | 'name' | 'count' | 'diagnostic_context'>,
): SveltosDetailRouteTarget | null {
  if (issue && isSveltosProfileRef(issue)) {
    if (isSveltosTargetRef(ref)) {
      return {
        group: SVELTOS_CONFIG_GROUP,
        kind: issue.kind,
        namespace: issue.namespace || undefined,
        name: issue.name,
        target: sveltosTargetUrlParam({ kind: ref.kind, namespace: ref.namespace, name: ref.name }),
      }
    }
    const isSubject =
      (ref.group ?? '') === (issue.group ?? '') &&
      ref.kind === issue.kind &&
      (ref.namespace ?? '') === (issue.namespace ?? '') &&
      ref.name === issue.name
    if (isSubject) {
      const targetFact = issue.diagnostic_context?.facts?.find(f => f.type === 'sveltos_affected_clusters')
      const targetRefs = targetFact?.refs?.filter(isSveltosTargetRef) ?? []
      const singleTarget = targetRefs.length === 1 && (issue.count ?? 0) <= 1 ? targetRefs[0] : undefined
      return {
        group: SVELTOS_CONFIG_GROUP,
        kind: issue.kind,
        namespace: issue.namespace || undefined,
        name: issue.name,
        target: singleTarget
          ? sveltosTargetUrlParam({ kind: singleTarget.kind, namespace: singleTarget.namespace, name: singleTarget.name })
          : undefined,
      }
    }
  }
  if (issue && isSveltosTargetRef(issue) && isSveltosProfileRef(ref)) {
    return {
      group: SVELTOS_CONFIG_GROUP,
      kind: ref.kind,
      namespace: ref.namespace || undefined,
      name: ref.name,
      target: sveltosTargetUrlParam({ kind: issue.kind, namespace: issue.namespace, name: issue.name }),
    }
  }
  if (ref.group === SVELTOS_CLUSTER_GROUP && ref.kind === 'SveltosCluster' && ref.namespace && ref.name) {
    return {
      group: ref.group,
      kind: ref.kind,
      namespace: ref.namespace,
      name: ref.name,
    }
  }
  return null
}

/**
 * Resolves a Radar GitOps detail URL for a resource clicked inside a Sveltos
 * issue, pinning `?target=` when opening a profile for a specific cluster.
 */
export function sveltosIssueGitOpsPath(
  ref: IssueResourceRef,
  issue?: Pick<Issue, 'group' | 'kind' | 'namespace' | 'name' | 'count' | 'diagnostic_context'>,
): string | null {
  const detail = sveltosIssueGitOpsTarget(ref, issue)
  if (!detail) return null
  if (detail.kind === 'ClusterProfile' || detail.kind === 'Profile') {
    const base = resolveSveltosDetailPath({
      group: detail.group ?? SVELTOS_CONFIG_GROUP,
      kind: detail.kind,
      namespace: detail.namespace,
      name: detail.name,
    })
    return detail.target ? `${base}&target=${encodeURIComponent(detail.target)}` : base
  }
  return resolveSveltosDetailPath({
    group: detail.group ?? SVELTOS_CLUSTER_GROUP,
    kind: detail.kind,
    namespace: detail.namespace,
    name: detail.name,
  })
}
