import { useCallback } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import {
  gitOpsRouteForOwner,
  SVELTOS_CONFIG_GROUP,
  type GitOpsOwnerRef,
  type SveltosHostLink,
} from '@skyhook-io/k8s-ui'
import type { SveltosDetailRouteTarget } from '@skyhook-io/k8s-ui/types/sveltos'
import { useNavCustomization } from '../../context/NavCustomization'
import { withCrossViewParams } from '../../utils/navigation'

export function gitOpsDetailPath(kind: string, namespace: string, name: string): string {
  return `/gitops/detail/${encodeURIComponent(kind)}/${encodeURIComponent(namespace || '_')}/${encodeURIComponent(name)}`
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

export function defaultGitOpsDetailPath(
  target: SveltosDetailRouteTarget,
  currentParams?: URLSearchParams,
): string {
  if (target.kind === 'Profile' || target.kind === 'ClusterProfile') {
    const plural = target.kind === 'Profile' ? 'profiles' : 'clusterprofiles'
    const namespace = target.kind === 'Profile' ? target.namespace ?? '' : ''
    const path = `${gitOpsDetailPath(plural, namespace, target.name)}?${new URLSearchParams({ apiGroup: SVELTOS_CONFIG_GROUP })}`
    const params = new URLSearchParams()
    if (target.target) params.set('target', target.target)
    if (target.tab) params.set('tab', target.tab)
    return params.size ? `${path}&${params}` : path
  }
  const plural = target.kind === 'Cluster' ? 'clusters' : 'sveltosclusters'
  const path = `${gitOpsDetailPath(plural, target.namespace ?? '', target.name)}?${new URLSearchParams({ apiGroup: target.group })}`
  if (currentParams?.get('view') !== 'clusters') return path
  const search = new URLSearchParams()
  copyClusterFilters(currentParams, search)
  return search.size ? `${path}&${search}` : path
}

export function useGitOpsDetailNav() {
  const navigate = useNavigate()
  const [searchParams] = useSearchParams()
  const { resolveGitOpsDetailRoute, onHostNavigate } = useNavCustomization()
  const searchString = searchParams.toString()

  const resolveHref = useCallback(
    (target: SveltosDetailRouteTarget): string => {
      if (resolveGitOpsDetailRoute) {
        return resolveGitOpsDetailRoute(target)
      }
      return withCrossViewParams(defaultGitOpsDetailPath(target, searchParams), searchString)
    },
    [resolveGitOpsDetailRoute, searchParams, searchString],
  )

  const navigateToDetail = useCallback(
    (target: SveltosDetailRouteTarget) => {
      const url = resolveHref(target)
      if (resolveGitOpsDetailRoute) {
        if (onHostNavigate) onHostNavigate(url)
        else window.location.assign(url)
        return
      }
      navigate(url)
    },
    [resolveHref, resolveGitOpsDetailRoute, onHostNavigate, navigate],
  )

  const detailLink = useCallback(
    (target: SveltosDetailRouteTarget): SveltosHostLink => {
      return {
        href: resolveHref(target),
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
      navigate(withCrossViewParams(gitOpsRouteForOwner(owner), searchString))
    },
    [navigate, searchString],
  )

  return {
    navigateToDetail,
    detailLink,
    openOwner,
  }
}
