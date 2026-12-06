import type { SveltosClusterRef } from '@skyhook-io/k8s-ui'
import { withCrossViewParams } from '../../utils/navigation'

export function gitOpsDetailPath(kind: string, namespace: string, name: string): string {
  return `/gitops/detail/${encodeURIComponent(kind)}/${encodeURIComponent(namespace || '_')}/${encodeURIComponent(name)}`
}

export function sveltosClusterLocation(
  ref: Pick<SveltosClusterRef, 'group' | 'kind' | 'namespace' | 'name'>,
  currentParams: URLSearchParams,
) {
  const search = new URLSearchParams({ apiGroup: ref.group })
  if (currentParams.get('view') === 'clusters') copyClusterFilters(currentParams, search)
  const pathname = gitOpsDetailPath(ref.kind === 'Cluster' ? 'clusters' : 'sveltosclusters', ref.namespace, ref.name)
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
