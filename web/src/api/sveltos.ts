import { useInfiniteQuery, useQuery, type InfiniteData } from '@tanstack/react-query'
import {
  parseSveltosTargetParam,
  sveltosClusterApiPath,
  sveltosProfileApiPath,
  type SveltosClusterDetail,
  type SveltosOverview,
  type SveltosProfileDetail,
  type SveltosTargetState,
} from '@skyhook-io/k8s-ui'
import { fetchJSON, isStillLoadingError, isUnretryableReadError, useRadarFeature } from './client'
import { getApiBase } from './config'
import { isRadarFeatureUnsupported, shouldRetryRadarQuery } from './radarFeatures'

function retrySveltosQuery(failureCount: number, error: unknown): boolean {
  if (isUnretryableReadError(error) || isRadarFeatureUnsupported(error)) return false
  if (isStillLoadingError(error)) return failureCount < 5
  return shouldRetryRadarQuery(failureCount, error)
}

export function useSveltosOverview(
  namespaces: string[],
  options?: { enabled?: boolean; refetchInterval?: number | false; include?: string },
) {
  const { support, guard, gatedKey, upgrade } = useRadarFeature('sveltosDelivery')
  const base = getApiBase()
  const ns = [...namespaces].sort().join(',')
  const include = options?.include?.trim() ?? ''

  const query = useQuery<SveltosOverview>({
    queryKey: ['sveltos', 'overview', base, ns, include, ...gatedKey],
    queryFn: ({ signal }) => {
      const params = new URLSearchParams()
      if (ns) params.set('namespaces', ns)
      if (include) params.set('include', include)
      const qs = params.toString()
      return guard(() => fetchJSON<SveltosOverview>(`/sveltos/overview${qs ? `?${qs}` : ''}`, signal))
    },
    enabled: (options?.enabled ?? true) && support !== 'unsupported',
    staleTime: 30_000,
    refetchInterval: options?.refetchInterval ?? 120_000,
    retry: retrySveltosQuery,
  })

  return { ...query, support, upgrade }
}

export function useSveltosClusterDetail(
  type: 'sveltos' | 'capi',
  namespace: string,
  name: string,
  options?: { enabled?: boolean },
) {
  const { support, guard, gatedKey, upgrade } = useRadarFeature('sveltosClusters')
  const base = getApiBase()

  const query = useQuery<SveltosClusterDetail>({
    queryKey: ['sveltos', 'cluster', base, type, namespace, name, ...gatedKey],
    queryFn: ({ signal }) =>
      guard(() => fetchJSON<SveltosClusterDetail>(sveltosClusterApiPath(type, namespace, name), signal)),
    enabled: (options?.enabled ?? true) && Boolean(namespace && name) && support !== 'unsupported',
    staleTime: 15_000,
    refetchInterval: 120_000,
    retry: retrySveltosQuery,
  })

  return { ...query, support, upgrade }
}

export interface SveltosProfileDetailParams {
  namespaces?: string[]
  target?: string
  limit?: number
  q?: string
  state?: SveltosTargetState
}

export function useSveltosProfileDetail(
  kind: string,
  namespace: string,
  name: string,
  params: SveltosProfileDetailParams = {},
  options?: { enabled?: boolean },
) {
  const { support, guard, gatedKey, upgrade } = useRadarFeature('sveltosDelivery')
  const base = getApiBase()
  const isClusterScoped = kind.toLowerCase() === 'clusterprofile' || kind.toLowerCase() === 'clusterprofiles'
  const ns = isClusterScoped && params.namespaces?.length ? [...params.namespaces].sort().join(',') : ''
  const targetApiKey = parseSveltosTargetParam(params.target)?.apiKey ?? ''
  const limit = params.limit ?? 50
  const trimmedQ = params.q?.trim() ?? ''
  const state = params.state ?? ''

  const query = useInfiniteQuery<
    SveltosProfileDetail,
    Error,
    InfiniteData<SveltosProfileDetail, number>,
    readonly unknown[],
    number
  >({
    queryKey: [
      'sveltos',
      'profile',
      base,
      kind,
      namespace,
      name,
      ns,
      targetApiKey,
      limit,
      trimmedQ,
      state,
      ...gatedKey,
    ],
    initialPageParam: 0,
    queryFn: ({ pageParam, signal }) => {
      const search = new URLSearchParams()
      if (ns) search.set('namespaces', ns)
      if (targetApiKey) search.set('target', targetApiKey)
      if (pageParam > 0) search.set('offset', String(pageParam))
      if (limit !== 50) search.set('limit', String(limit))
      if (trimmedQ) search.set('q', trimmedQ)
      if (state) search.set('state', state)
      const qs = search.toString()
      const path = sveltosProfileApiPath(kind, namespace, name)
      return guard(() => fetchJSON<SveltosProfileDetail>(`${path}${qs ? `?${qs}` : ''}`, signal))
    },
    getNextPageParam: (lastPage) => (lastPage.hasMore ? lastPage.nextOffset : undefined),
    enabled: (options?.enabled ?? true) && Boolean(kind && name) && support !== 'unsupported',
    staleTime: 15_000,
    refetchInterval: 120_000,
    placeholderData: (prev, prevQuery) =>
      prevQuery?.queryKey[2] === base &&
      prevQuery?.queryKey[3] === kind &&
      prevQuery?.queryKey[4] === namespace &&
      prevQuery?.queryKey[5] === name &&
      prevQuery?.queryKey[6] === ns
        ? prev
        : undefined,
    retry: retrySveltosQuery,
  })

  return { ...query, support, upgrade }
}

export function useSveltosTargetEvidence(
  kind: string,
  namespace: string,
  name: string,
  targetParam: string,
  options?: { enabled?: boolean; namespaces?: string[] },
) {
  const { support, guard, gatedKey, upgrade } = useRadarFeature('sveltosEvidence')
  const base = getApiBase()
  const isClusterScoped = kind.toLowerCase() === 'clusterprofile' || kind.toLowerCase() === 'clusterprofiles'
  const ns = isClusterScoped && options?.namespaces?.length ? [...options.namespaces].sort().join(',') : ''
  const parsedTarget = parseSveltosTargetParam(targetParam)
  const targetApiKey = parsedTarget?.apiKey ?? ''

  const query = useQuery<SveltosProfileDetail>({
    queryKey: ['sveltos', 'profile-evidence', base, kind, namespace, name, ns, targetApiKey, ...gatedKey],
    queryFn: ({ signal }) => {
      const search = new URLSearchParams()
      if (ns) search.set('namespaces', ns)
      if (targetApiKey) search.set('target', targetApiKey)
      search.set('include', 'evidence')
      const path = sveltosProfileApiPath(kind, namespace, name)
      return guard(() => fetchJSON<SveltosProfileDetail>(`${path}?${search.toString()}`, signal))
    },
    enabled: (options?.enabled ?? true) && Boolean(kind && name && targetApiKey) && support === 'supported',
    staleTime: 15_000,
    refetchInterval: 120_000,
    retry: retrySveltosQuery,
  })

  // The server places the requested target in targets[] when it falls on the
  // returned page and only populates pinnedTarget when it falls outside it.
  const target =
    query.data?.pinnedTarget ??
    (parsedTarget
      ? query.data?.targets?.find(
          item =>
            item.ref.kind === parsedTarget.kind &&
            item.ref.namespace === parsedTarget.namespace &&
            item.ref.name === parsedTarget.name,
        )
      : undefined)

  return { ...query, target, support, upgrade }
}

export function useSveltosPlanOverview(
  kind: string,
  namespace: string,
  name: string,
  options?: { enabled?: boolean; namespaces?: string[] },
) {
  const { support, guard, gatedKey, upgrade } = useRadarFeature('sveltosEvidence')
  const base = getApiBase()
  const isClusterScoped = kind.toLowerCase() === 'clusterprofile' || kind.toLowerCase() === 'clusterprofiles'
  const ns = isClusterScoped && options?.namespaces?.length ? [...options.namespaces].sort().join(',') : ''

  const query = useQuery<SveltosProfileDetail>({
    queryKey: ['sveltos', 'profile-plan-overview', base, kind, namespace, name, ns, ...gatedKey],
    queryFn: ({ signal }) => {
      const search = new URLSearchParams()
      if (ns) search.set('namespaces', ns)
      search.set('include', 'plan-overview')
      search.set('limit', '1')
      const path = sveltosProfileApiPath(kind, namespace, name)
      return guard(() => fetchJSON<SveltosProfileDetail>(`${path}?${search.toString()}`, signal))
    },
    enabled: (options?.enabled ?? true) && Boolean(kind && name) && support === 'supported',
    staleTime: 15_000,
    refetchInterval: 120_000,
    retry: retrySveltosQuery,
  })

  return { ...query, support, upgrade }
}

export function useSveltosClusterApplied(
  type: 'sveltos' | 'capi',
  namespace: string,
  name: string,
  options?: { enabled?: boolean },
) {
  const { support, guard, gatedKey, upgrade } = useRadarFeature('sveltosEvidence')
  const base = getApiBase()

  const query = useQuery<SveltosClusterDetail>({
    queryKey: ['sveltos', 'cluster-applied', base, type, namespace, name, ...gatedKey],
    queryFn: ({ signal }) =>
      guard(() => fetchJSON<SveltosClusterDetail>(`${sveltosClusterApiPath(type, namespace, name)}?include=applied`, signal)),
    enabled: (options?.enabled ?? true) && Boolean(namespace && name) && support === 'supported',
    staleTime: 15_000,
    refetchInterval: 120_000,
    retry: retrySveltosQuery,
  })

  return { ...query, support, upgrade }
}
