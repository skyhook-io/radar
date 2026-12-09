import { useCallback, useEffect, useRef, useState } from 'react'
import { keepPreviousData, useInfiniteQuery, useQuery, useQueryClient, type InfiniteData } from '@tanstack/react-query'
import {
  SVELTOS_PAUSE_ANNOTATION,
  parseSveltosTargetParam,
  sveltosClusterApiPath,
  sveltosProfileApiPath,
  type SveltosClusterDetail,
  type SveltosOverview,
  type SveltosPauseState,
  type SveltosProfileDetail,
  type SveltosTargetState,
} from '@skyhook-io/k8s-ui'
import { fetchJSON, isStillLoadingError, isUnretryableReadError, useRadarFeature } from './client'
import { getApiBase } from './config'
import { isRadarFeatureUnsupported, shouldRetryRadarQuery } from './radarFeatures'

export interface SveltosExpectedProfileWrite {
  kind: 'clusterprofiles' | 'profiles'
  namespace: string
  name: string
  uid?: string
  resourceVersion: string
  paused: boolean
  pauseAnnotationPresent: boolean
  pauseState: SveltosPauseState
  reconciliationLabel?: string
}

export function sveltosProfileExpectedWriteKey(apiBase: string, kind: string, namespace: string, name: string) {
  return ['sveltos', 'profile-expected-write', apiBase.replace(/\/+$/, ''), kind, namespace, name] as const
}

export function sveltosOverviewExpectedWriteKey(apiBase: string) {
  return ['sveltos', 'overview-expected-write', apiBase.replace(/\/+$/, '')] as const
}

export function applyWrittenPauseToProfileDetail(
  page: SveltosProfileDetail,
  written: Pick<
    SveltosExpectedProfileWrite,
    'resourceVersion' | 'paused' | 'pauseAnnotationPresent' | 'pauseState' | 'reconciliationLabel'
  >,
): SveltosProfileDetail {
  const annotations = { ...page.annotations }
  if (written.pauseAnnotationPresent) annotations[SVELTOS_PAUSE_ANNOTATION] ??= 'true'
  else delete annotations[SVELTOS_PAUSE_ANNOTATION]
  return {
    ...page,
    resourceVersion: written.resourceVersion || page.resourceVersion,
    annotations,
    paused: written.paused,
    pauseAnnotationPresent: written.pauseAnnotationPresent,
    pauseState: written.pauseState,
    reconciliationLabel: written.reconciliationLabel,
  }
}

export function applyWrittenPauseToOverview(
  overview: SveltosOverview,
  written: Pick<
    SveltosExpectedProfileWrite,
    'kind' | 'namespace' | 'name' | 'resourceVersion' | 'paused' | 'pauseAnnotationPresent' | 'pauseState' | 'reconciliationLabel'
  >,
): SveltosOverview {
  if (!overview.profiles) return overview
  const expectedKind = written.kind === 'clusterprofiles' ? 'ClusterProfile' : 'Profile'
  return {
    ...overview,
    profiles: overview.profiles.map(item =>
      item.kind === expectedKind && item.namespace === written.namespace && item.name === written.name
        ? {
          ...item,
          resourceVersion: written.resourceVersion || item.resourceVersion,
          paused: written.paused,
          pauseAnnotationPresent: written.pauseAnnotationPresent,
          pauseState: written.pauseState,
          reconciliationLabel: written.reconciliationLabel,
        }
        : item,
    ),
  }
}

function retrySveltosQuery(failureCount: number, error: unknown): boolean {
  if (isUnretryableReadError(error) || isRadarFeatureUnsupported(error)) return false
  if (isStillLoadingError(error)) return failureCount < 5
  return shouldRetryRadarQuery(failureCount, error)
}

export function useSveltosOverview(
  namespaces: string[],
  options?: { enabled?: boolean; refetchInterval?: number | false; include?: string },
) {
  const { support, guard, gatedKey, upgrade } = useRadarFeature('sveltos')
  const queryClient = useQueryClient()
  const base = getApiBase()
  const ns = [...namespaces].sort().join(',')
  const include = options?.include?.trim() ?? ''

  const query = useQuery<SveltosOverview>({
    queryKey: ['sveltos', 'overview', base, ns, include, ...gatedKey],
    queryFn: async ({ signal }) => {
      const params = new URLSearchParams()
      if (ns) params.set('namespaces', ns)
      if (include) params.set('include', include)
      const expectedKey = sveltosOverviewExpectedWriteKey(base)
      const expected = queryClient.getQueryData<SveltosExpectedProfileWrite>(expectedKey)
      if (expected?.resourceVersion) {
        params.set('expectedProfile', `${expected.kind}/${expected.namespace || '_'}/${expected.name}`)
        params.set('expectedResourceVersion', expected.resourceVersion)
        if (expected.uid) params.set('expectedUid', expected.uid)
      }
      const qs = params.toString()
      const data = await guard(() => fetchJSON<SveltosOverview>(`/sveltos/overview${qs ? `?${qs}` : ''}`, signal))
      const current = queryClient.getQueryData<SveltosExpectedProfileWrite>(expectedKey)
      if (!current || !data.profiles) return data
      const expectedKind = current.kind === 'clusterprofiles' ? 'ClusterProfile' : 'Profile'
      const item = data.profiles.find(
        p => p.kind === expectedKind && p.namespace === current.namespace && p.name === current.name,
      )
      if (!item) return data
      if ((current.uid && item.uid && item.uid !== current.uid) || item.resourceVersion === current.resourceVersion) {
        queryClient.removeQueries({ queryKey: expectedKey, exact: true })
        return data
      }
      return applyWrittenPauseToOverview(data, current)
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
  const { support, guard, gatedKey, upgrade } = useRadarFeature('sveltos')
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
  options?: { enabled?: boolean; refetchInterval?: number | false; refetchOnMount?: boolean | 'always' },
) {
  const { support, guard, gatedKey, upgrade } = useRadarFeature('sveltos')
  const queryClient = useQueryClient()
  const base = getApiBase()
  const isClusterScoped = kind.toLowerCase() === 'clusterprofile' || kind.toLowerCase() === 'clusterprofiles'
  const ns = isClusterScoped && params.namespaces?.length ? [...params.namespaces].sort().join(',') : ''
  const targetApiKey = parseSveltosTargetParam(params.target)?.apiKey ?? ''
  const limit = params.limit ?? 50
  const trimmedQ = params.q?.trim() ?? ''
  const state = params.state ?? ''

  const scopeKey = `${base}|${kind}|${namespace}|${name}|${ns}|${targetApiKey}|${limit}|${trimmedQ}|${state}`
  const [resetState, setResetState] = useState<{ scopeKey: string; count: number }>({ scopeKey, count: 0 })
  const consecutiveResets = resetState.scopeKey === scopeKey ? resetState.count : 0

  const queryKey = [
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
  ] as const

  const query = useInfiniteQuery<
    SveltosProfileDetail,
    Error,
    InfiniteData<SveltosProfileDetail, string | undefined>,
    readonly unknown[],
    string | undefined
  >({
    queryKey,
    initialPageParam: undefined,
    queryFn: async ({ pageParam, signal }) => {
      const search = new URLSearchParams()
      if (ns) search.set('namespaces', ns)
      if (targetApiKey) search.set('target', targetApiKey)
      if (pageParam) search.set('cursor', pageParam)
      if (limit !== 50) search.set('limit', String(limit))
      if (trimmedQ) search.set('q', trimmedQ)
      if (state) search.set('state', state)
      const expectedKey = sveltosProfileExpectedWriteKey(base, kind, namespace, name)
      const expected = queryClient.getQueryData<SveltosExpectedProfileWrite>(expectedKey)
      if (expected?.resourceVersion) {
        search.set('expectedResourceVersion', expected.resourceVersion)
        if (expected.uid) search.set('expectedUid', expected.uid)
      }
      const qs = search.toString()
      const path = sveltosProfileApiPath(kind, namespace, name)
      let data = await guard(() => fetchJSON<SveltosProfileDetail>(`${path}${qs ? `?${qs}` : ''}`, signal))
      const current = queryClient.getQueryData<SveltosExpectedProfileWrite>(expectedKey)
      if (current) {
        if ((current.uid && data.uid && data.uid !== current.uid) || data.resourceVersion === current.resourceVersion) {
          queryClient.removeQueries({ queryKey: expectedKey, exact: true })
        } else {
          data = applyWrittenPauseToProfileDetail(data, current)
        }
      }
      if (pageParam && data.targets?.pageReset) {
        setResetState(prev => ({
          scopeKey,
          count: prev.scopeKey === scopeKey ? prev.count + 1 : 1,
        }))
      } else {
        setResetState(prev => (prev.scopeKey === scopeKey && prev.count === 0 ? prev : { scopeKey, count: 0 }))
      }
      return data
    },
    getNextPageParam: (lastPage) => (lastPage.targets?.hasMore && lastPage.targets.nextCursor ? lastPage.targets.nextCursor : undefined),
    select: (infinite) => {
      // On pageReset: true, replace accumulated pages with the returned page-1 payload (never append).
      let lastResetIdx = -1
      for (let i = infinite.pages.length - 1; i >= 0; i--) {
        if (infinite.pages[i]?.targets?.pageReset) {
          lastResetIdx = i
          break
        }
      }
      if (lastResetIdx <= 0) return infinite
      return {
        pages: infinite.pages.slice(lastResetIdx),
        pageParams: infinite.pageParams.slice(lastResetIdx),
      }
    },
    enabled: (options?.enabled ?? true) && Boolean(kind && name) && support !== 'unsupported',
    staleTime: 15_000,
    refetchInterval: options?.refetchInterval !== undefined ? options.refetchInterval : 120_000,
    ...(options?.refetchOnMount !== undefined ? { refetchOnMount: options.refetchOnMount } : {}),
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

  const reloadPages = useCallback(() => {
    setResetState({ scopeKey, count: 0 })
    void queryClient.resetQueries({ queryKey, exact: true })
  }, [queryClient, queryKey, scopeKey])

  const lastPage = query.data?.pages[query.data.pages.length - 1]
  const pageReset = Boolean(lastPage?.targets?.pageReset)
  const pageResetPaused = consecutiveResets >= 2

  return { ...query, support, upgrade, pageReset, pageResetPaused, reloadPages }
}

export function useSveltosTargetEvidence(
  kind: string,
  namespace: string,
  name: string,
  targetParam: string,
  options?: { enabled?: boolean; namespaces?: string[] },
) {
  const { support, guard, gatedKey, upgrade } = useRadarFeature('sveltos')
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

  const target =
    query.data?.selectedTarget?.target ??
    query.data?.selectedTarget?.removalPreview ??
    (parsedTarget
      ? query.data?.targets?.items?.find(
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
  const { support, guard, gatedKey, upgrade } = useRadarFeature('sveltos')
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
  const { support, guard, gatedKey, upgrade } = useRadarFeature('sveltos')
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

export function useSveltosProfileExplain(
  kind: string,
  namespace: string,
  name: string,
  explainApiKeys: readonly string[],
  options?: { enabled?: boolean },
) {
  const { support, guard, gatedKey, upgrade } = useRadarFeature('sveltos')
  const base = getApiBase()
  const keys = explainApiKeys.filter(Boolean)
  const explainParam = keys.join(',')

  const query = useQuery<SveltosProfileDetail>({
    queryKey: ['sveltos', 'profile-explain', base, kind, namespace, name, explainParam, ...gatedKey],
    queryFn: ({ signal }) => {
      const search = new URLSearchParams()
      search.set('explain', explainParam)
      search.set('limit', '1')
      const path = sveltosProfileApiPath(kind, namespace, name)
      return guard(() => fetchJSON<SveltosProfileDetail>(`${path}?${search.toString()}`, signal))
    },
    enabled: (options?.enabled ?? true) && Boolean(kind && name && explainParam) && support === 'supported',
    staleTime: 15_000,
    refetchInterval: 120_000,
    retry: retrySveltosQuery,
  })

  return { ...query, support, upgrade }
}

export function useSveltosProfileExplainCandidates(
  kind: string,
  namespace: string,
  name: string,
  params: { q?: string; limit?: number; namespaces?: string[] } = {},
  options?: { enabled?: boolean },
) {
  const { support, guard, gatedKey, upgrade } = useRadarFeature('sveltos')
  const base = getApiBase()
  const isClusterScoped = kind.toLowerCase() === 'clusterprofile' || kind.toLowerCase() === 'clusterprofiles'
  const ns = isClusterScoped && params.namespaces?.length ? [...params.namespaces].sort().join(',') : ''
  const trimmedQ = params.q?.trim() ?? ''
  const limit = params.limit ?? 50

  const query = useQuery<SveltosProfileDetail>({
    queryKey: ['sveltos', 'profile-explain-candidates', base, kind, namespace, name, ns, trimmedQ, limit, ...gatedKey],
    queryFn: ({ signal }) => {
      const search = new URLSearchParams()
      search.set('include', 'explain-candidates')
      if (ns) search.set('namespaces', ns)
      if (trimmedQ) search.set('q', trimmedQ)
      if (limit !== 50) search.set('limit', String(limit))
      const path = sveltosProfileApiPath(kind, namespace, name)
      return guard(() => fetchJSON<SveltosProfileDetail>(`${path}?${search.toString()}`, signal))
    },
    placeholderData: keepPreviousData,
    enabled: (options?.enabled ?? true) && Boolean(kind && name) && support === 'supported',
    staleTime: 15_000,
    refetchInterval: false,
    retry: retrySveltosQuery,
  })

  return { ...query, support, upgrade }
}

export function useSveltosClusterNonTargeting(
  type: 'sveltos' | 'capi',
  namespace: string,
  name: string,
  params: { q?: string; limit?: number } = {},
  options?: { enabled?: boolean },
) {
  const { support, guard, gatedKey, upgrade } = useRadarFeature('sveltos')
  const base = getApiBase()
  const trimmedQ = params.q?.trim() ?? ''
  const limit = params.limit ?? 50
  const isEnabled = (options?.enabled ?? true) && Boolean(namespace && name) && support === 'supported'

  const [firstPageSeq, setFirstPageSeq] = useState(0)

  // Page 0 uses useQuery so background polling and event invalidation refetch
  // only the first page (and nothing at all while the section is closed).
  const firstPageQuery = useQuery<SveltosClusterDetail>({
    queryKey: ['sveltos', 'cluster-non-targeting', base, type, namespace, name, trimmedQ, limit, ...gatedKey],
    queryFn: async ({ signal }) => {
      const search = new URLSearchParams()
      search.set('include', 'non-targeting')
      if (limit !== 50) search.set('limit', String(limit))
      if (trimmedQ) search.set('q', trimmedQ)
      const path = sveltosClusterApiPath(type, namespace, name)
      const data = await guard(() => fetchJSON<SveltosClusterDetail>(`${path}?${search.toString()}`, signal))
      setFirstPageSeq(seq => seq + 1)
      return data
    },
    enabled: isEnabled,
    staleTime: 15_000,
    refetchInterval: isEnabled ? 120_000 : false,
    retry: retrySveltosQuery,
  })

  const scopeKey = `${base}|${type}|${namespace}|${name}|${trimmedQ}|${limit}|${isEnabled}|${firstPageQuery.dataUpdatedAt}|${firstPageSeq}`
  const [extraState, setExtraState] = useState<{
    scopeKey: string
    pages: SveltosClusterDetail[]
    fetching: boolean
    error: Error | null
  }>({
    scopeKey,
    pages: [],
    fetching: false,
    error: null,
  })
  const abortRef = useRef<AbortController | null>(null)
  const activeScopeRef = useRef(scopeKey)
  activeScopeRef.current = scopeKey

  useEffect(() => {
    return () => {
      abortRef.current?.abort()
      abortRef.current = null
    }
  }, [scopeKey])

  const extraPages = extraState.scopeKey === scopeKey ? extraState.pages : []
  const isFetchingNextPage = extraState.scopeKey === scopeKey && extraState.fetching
  const nextPageError = extraState.scopeKey === scopeKey ? extraState.error : null
  const pages = firstPageQuery.data ? [firstPageQuery.data, ...extraPages] : undefined
  const lastPage = pages?.[pages.length - 1]
  const hasNextPage = Boolean(lastPage?.hasMore && lastPage?.nextOffset !== undefined)

  const fetchNextPage = useCallback(async () => {
    if (!isEnabled || isFetchingNextPage || !lastPage?.hasMore || lastPage.nextOffset === undefined) {
      return
    }
    const requestScope = activeScopeRef.current
    abortRef.current?.abort()
    const controller = new AbortController()
    abortRef.current = controller
    setExtraState(prev => ({
      scopeKey: requestScope,
      pages: prev.scopeKey === requestScope ? prev.pages : [],
      fetching: true,
      error: null,
    }))
    try {
      const search = new URLSearchParams()
      search.set('include', 'non-targeting')
      search.set('offset', String(lastPage.nextOffset))
      if (limit !== 50) search.set('limit', String(limit))
      if (trimmedQ) search.set('q', trimmedQ)
      const path = sveltosClusterApiPath(type, namespace, name)
      const nextPage = await guard(() => fetchJSON<SveltosClusterDetail>(`${path}?${search.toString()}`, controller.signal))
      if (activeScopeRef.current !== requestScope || controller.signal.aborted) return
      setExtraState(prev => ({
        scopeKey: requestScope,
        pages: prev.scopeKey === requestScope ? [...prev.pages, nextPage] : [nextPage],
        fetching: false,
        error: null,
      }))
    } catch (err) {
      if (activeScopeRef.current !== requestScope || controller.signal.aborted) return
      const nextErr = err instanceof Error ? err : new Error(String(err))
      setExtraState(prev => ({
        scopeKey: requestScope,
        pages: prev.scopeKey === requestScope ? prev.pages : [],
        fetching: false,
        error: nextErr,
      }))
    } finally {
      if (abortRef.current === controller) {
        abortRef.current = null
      }
      setExtraState(prev =>
        prev.scopeKey === requestScope && prev.fetching ? { ...prev, fetching: false } : prev,
      )
    }
  }, [guard, isEnabled, isFetchingNextPage, lastPage, limit, name, namespace, trimmedQ, type])

  const error = firstPageQuery.error ?? nextPageError

  return {
    ...firstPageQuery,
    error,
    isError: firstPageQuery.isError || Boolean(nextPageError),
    data: pages ? { pages } : undefined,
    hasNextPage,
    fetchNextPage,
    isFetchingNextPage,
    support,
    upgrade,
  }
}
