import { useCallback } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import {
  SVELTOS_CAPI_GROUP,
  SVELTOS_CLUSTER_GROUP,
  SVELTOS_CONFIG_GROUP,
  gitOpsDetailTargetForOwner,
  gitOpsRouteForKind,
  gitOpsRouteForOwner,
  isSveltosDetailRouteTarget,
  type SveltosDetailRouteTarget,
  sveltosClusterGitOpsPath,
  sveltosProfileGitOpsPath,
  type GitOpsOwnerRef,
  type SveltosRef,
  type SveltosHostLink,
} from '@skyhook-io/k8s-ui'
import { useNavCustomization } from '../../context/NavCustomization'
import { withCrossViewParams } from '../../utils/navigation'

export function gitOpsDetailPath(kind: string, namespace: string, name: string): string {
  return `/gitops/detail/${encodeURIComponent(kind)}/${encodeURIComponent(namespace || '_')}/${encodeURIComponent(name)}`
}

export function sveltosClusterLocation(
  ref: Pick<SveltosRef, 'group' | 'kind' | 'namespace' | 'name'>,
  currentParams: URLSearchParams,
) {
  const search = new URLSearchParams({ apiGroup: ref.group ?? (ref.kind === 'Cluster' ? SVELTOS_CAPI_GROUP : SVELTOS_CLUSTER_GROUP) })
  if (currentParams.get('view') === 'clusters') copyClusterFilters(currentParams, search)
  const pathname = gitOpsDetailPath(ref.kind === 'Cluster' ? 'clusters' : 'sveltosclusters', ref.namespace ?? '', ref.name)
  return withCrossViewParams(`${pathname}?${search}`, currentParams.toString())
}

export function sveltosClustersLocation(detailParams: URLSearchParams) {
  const search = new URLSearchParams({ view: 'clusters' })
  copyClusterFilters(detailParams, search)
  return withCrossViewParams(`/gitops?${search}`, detailParams.toString())
}

function copyClusterFilters(from: URLSearchParams, to: URLSearchParams) {
  for (const key of ['q', 'state']) {
    const value = from.get(key)
    if (value) to.set(key, value)
  }
}

const PLURAL_PORTAL_KINDS = new Set([
  'applications',
  'applicationsets',
  'appprojects',
  'kustomizations',
  'helmreleases',
])

export function defaultGitOpsDetailPath(
  target: SveltosDetailRouteTarget,
  currentParams?: URLSearchParams,
): string | null {
  const kindLower = target.kind.toLowerCase()
  const namespace = target.namespace ?? ''
  let path: string | null = null

  if (
    target.group === SVELTOS_CONFIG_GROUP ||
    kindLower === 'clusterprofile' ||
    kindLower === 'clusterprofiles' ||
    kindLower === 'profile' ||
    kindLower === 'profiles'
  ) {
    const profileKind = kindLower === 'profile' || kindLower === 'profiles' ? 'Profile' : 'ClusterProfile'
    const base = sveltosProfileGitOpsPath(profileKind, namespace, target.name)
    path = target.target ? `${base}&target=${encodeURIComponent(target.target)}` : base
  } else if (
    target.group === SVELTOS_CLUSTER_GROUP ||
    target.group === SVELTOS_CAPI_GROUP ||
    kindLower === 'sveltoscluster' ||
    kindLower === 'sveltosclusters' ||
    kindLower === 'cluster' ||
    kindLower === 'clusters'
  ) {
    const isCapi = target.group === SVELTOS_CAPI_GROUP || kindLower === 'cluster' || kindLower === 'clusters'
    const ref = {
      group: target.group || (isCapi ? SVELTOS_CAPI_GROUP : SVELTOS_CLUSTER_GROUP),
      kind: isCapi ? 'Cluster' : 'SveltosCluster',
      namespace,
      name: target.name,
    }
    path = currentParams ? sveltosClusterLocation(ref, currentParams) : sveltosClusterGitOpsPath(ref)
  } else if (PLURAL_PORTAL_KINDS.has(kindLower)) {
    path = gitOpsDetailPath(kindLower, namespace, target.name)
  } else {
    path = gitOpsRouteForKind(target.kind, namespace, target.name, target.group, target.group !== undefined)
  }

  if (!path) return null

  const url = new URL(path, 'http://radar.local')
  if (target.tab) url.searchParams.set('tab', target.tab)
  const hash = target.hash ? `#${target.hash.replace(/^#/, '')}` : ''
  return `${url.pathname}${url.search}${hash}`
}

export function useGitOpsDetailNav() {
  const navigate = useNavigate()
  const [searchParams] = useSearchParams()
  const { resolveGitOpsDetailRoute, onHostNavigate } = useNavCustomization()
  const searchString = searchParams.toString()

  const resolveHref = useCallback(
    (target: SveltosDetailRouteTarget): string | undefined => {
      if (resolveGitOpsDetailRoute && isSveltosDetailRouteTarget(target)) {
        return resolveGitOpsDetailRoute(target)
      }
      const fallback = defaultGitOpsDetailPath(target, searchParams)
      return fallback ? withCrossViewParams(fallback, searchString) : undefined
    },
    [resolveGitOpsDetailRoute, searchParams, searchString],
  )

  const navigateToDetail = useCallback(
    (target: SveltosDetailRouteTarget, options?: { investigationRunID?: string | null }) => {
      if (resolveGitOpsDetailRoute && isSveltosDetailRouteTarget(target)) {
        const url = resolveGitOpsDetailRoute(target)
        if (onHostNavigate) onHostNavigate(url)
        else window.location.assign(url)
        return
      }
      const fallback = defaultGitOpsDetailPath(target, searchParams)
      if (!fallback) return
      const withParams = withCrossViewParams(fallback, searchString)
      if (options?.investigationRunID !== undefined) {
        const destination = new URL(withParams, window.location.origin)
        if (options.investigationRunID === null) destination.searchParams.delete('ai-run')
        else if (options.investigationRunID) destination.searchParams.set('ai-run', options.investigationRunID)
        navigate(`${destination.pathname}${destination.search}${destination.hash}`)
        return
      }
      navigate(withParams)
    },
    [resolveGitOpsDetailRoute, onHostNavigate, navigate, searchParams, searchString],
  )

  const detailLink = useCallback(
    (target: SveltosDetailRouteTarget): SveltosHostLink | undefined => {
      const href = resolveHref(target)
      if (!href) return undefined
      return {
        href,
        onClick: event => {
          event.preventDefault()
          navigateToDetail(target)
        },
      }
    },
    [resolveHref, navigateToDetail],
  )

  const openOwner = useCallback(
    (owner: GitOpsOwnerRef) => {
      const target = gitOpsDetailTargetForOwner(owner)
      if (target && resolveGitOpsDetailRoute && isSveltosDetailRouteTarget(target)) {
        navigateToDetail(target)
        return
      }
      navigate(withCrossViewParams(gitOpsRouteForOwner(owner), searchString))
    },
    [navigate, navigateToDetail, resolveGitOpsDetailRoute, searchString],
  )

  return {
    resolveHref,
    navigateToDetail,
    detailLink,
    openOwner,
    hasHostResolver: Boolean(resolveGitOpsDetailRoute),
  }
}
