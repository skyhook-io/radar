import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  keepPreviousData,
  useInfiniteQuery,
  useQuery,
  useQueryClient,
  type InfiniteData,
  type QueryClient,
} from '@tanstack/react-query'
import {
  parseSveltosTargetParam,
  sveltosClusterApiPath,
  sveltosClusterKey,
  sveltosProfileApiPath,
  type SveltosClusterDetail,
  type SveltosOverview,
  type SveltosProfileDetail,
  type SveltosProfileOverview,
  type SveltosRegistrationOverview,
  type SveltosTargetDetail,
  type SveltosTargetState,
} from '@skyhook-io/k8s-ui'
import { fetchJSON, isStillLoadingError, isUnretryableReadError, useRadarFeature } from './client'
import { getApiBase } from './config'
import { useCurrentConnectionId } from './connectionBinding'
import { isRadarFeatureUnsupported, shouldRetryRadarQuery } from './radarFeatures'

export type SveltosOverviewSection = 'profiles' | 'registrations'

function retrySveltosQuery(failureCount: number, error: unknown): boolean {
  if (isUnretryableReadError(error) || isRadarFeatureUnsupported(error)) return false
  if (isStillLoadingError(error)) return failureCount < 5
  return shouldRetryRadarQuery(failureCount, error)
}

function dedupeItems<TItem>(items: readonly TItem[], keyFn: (item: TItem) => string): TItem[] {
  const seen = new Set<string>()
  const merged: TItem[] = []
  for (const item of items) {
    const k = keyFn(item)
    if (seen.has(k)) continue
    seen.add(k)
    merged.push(item)
  }
  return merged
}

/**
 * Retains only the first page of matching infinite queries so a subsequent
 * refresh or event invalidation makes one page-0 read instead of replaying
 * every previously loaded continuation page.
 */
export function trimInfinitePages(
  queryClient: Pick<QueryClient, 'setQueriesData'>,
  queryKey: readonly unknown[],
): void {
  queryClient.setQueriesData<InfiniteData<unknown>>({ queryKey }, data =>
    data && data.pages.length > 1
      ? { pages: data.pages.slice(0, 1), pageParams: data.pageParams.slice(0, 1) }
      : data,
  )
}

function activePagesSinceReset<TPage>(pages: readonly TPage[], isReset: (page: TPage) => boolean): readonly TPage[] {
  for (let i = pages.length - 1; i >= 0; i--) {
    if (isReset(pages[i])) return pages.slice(i)
  }
  return pages
}

export function fetchSveltosProfileLiveReadback(
  kind: string,
  namespace: string,
  name: string,
  params?: URLSearchParams,
  signal?: AbortSignal,
): Promise<SveltosProfileDetail> {
  const search = params ? new URLSearchParams(params) : new URLSearchParams()
  search.set('refresh', '1')
  const path = sveltosProfileApiPath(kind, namespace, name)
  return fetchJSON<SveltosProfileDetail>(`${path}?${search.toString()}`, signal)
}

export function settleSveltosOverviewProfileRow(
  queryClient: Pick<QueryClient, 'setQueriesData'>,
  scope: { apiBase: string; namespaces: string; connectionId?: string },
  fresh: SveltosProfileDetail,
): void {
  const expectedConn = scope.connectionId || undefined
  queryClient.setQueriesData<InfiniteData<SveltosOverview, string | undefined>>(
    {
      queryKey: ['sveltos', 'overview', scope.apiBase, scope.namespaces, 'profiles'],
      predicate: query => {
        const keyConn = query.queryKey[5]
        const queryConn = typeof keyConn === 'string' && keyConn !== 'radar-feature-unsupported' ? keyConn : undefined
        return queryConn === expectedConn
      },
    },
    data => {
      if (!data) return data
      let changed = false
      const pages = data.pages.map(page => {
        if (!page.profiles?.length) return page
        let pageChanged = false
        const profiles = page.profiles.map(p => {
          if (p.kind !== fresh.kind || p.namespace !== fresh.namespace || p.name !== fresh.name) {
            return p
          }
          if (p.uid && fresh.uid && p.uid !== fresh.uid) {
            return p
          }
          pageChanged = true
          return {
            ...p,
            uid: fresh.uid,
            resourceVersion: fresh.resourceVersion,
            deletionTimestamp: fresh.deletionTimestamp,
            syncMode: fresh.syncMode,
            modeNote: fresh.modeNote,
            paused: fresh.paused,
            pauseAnnotationPresent: fresh.pauseAnnotationPresent,
            pauseState: fresh.pauseState,
            reconciliationLabel: fresh.reconciliationLabel,
            targetsNotEvaluated: fresh.targetsNotEvaluated,
            source: fresh.source,
            delivery: fresh.delivery,
            partial: fresh.partial,
            hasClusterPausedTarget: fresh.hasClusterPausedTarget,
            hasNonRetriableFailure: fresh.hasNonRetriableFailure,
          }
        })
        if (!pageChanged) return page
        changed = true
        return { ...page, profiles }
      })
      return changed ? { ...data, pages } : data
    },
  )
}

export function useSveltosOverview(
  namespaces: string[],
  options?: { enabled?: boolean; refetchInterval?: number | false; include?: SveltosOverviewSection },
) {
  const { support, guard, gatedKey, upgrade } = useRadarFeature('sveltos')
  const queryClient = useQueryClient()
  const base = getApiBase()
  const connectionId = useCurrentConnectionId(base)
  const ns = [...namespaces].sort().join(',')
  const section: SveltosOverviewSection = options?.include ?? 'profiles'
  const queryKey = useMemo(
    () => ['sveltos', 'overview', base, ns, section, ...(connectionId ? [connectionId] : []), ...gatedKey] as const,
    [base, ns, section, connectionId, gatedKey],
  )
  const scopeKey = `${base}|${connectionId ?? ''}|${ns}|${section}`
  const scopeKeyRef = useRef(scopeKey)
  scopeKeyRef.current = scopeKey
  const refreshAbortRef = useRef<AbortController | null>(null)
  const [writeRefreshFailure, setWriteRefreshFailure] = useState<{
    scopeKey: string
    failure: SveltosWriteRefreshFailure
  } | null>(null)

  useEffect(() => () => {
    refreshAbortRef.current?.abort()
    refreshAbortRef.current = null
  }, [scopeKey])

  const query = useInfiniteQuery<
    SveltosOverview,
    Error,
    InfiniteData<SveltosOverview, string | undefined>,
    typeof queryKey,
    string | undefined
  >({
    queryKey,
    initialPageParam: undefined,
    queryFn: ({ signal, pageParam }) => {
      const params = new URLSearchParams()
      if (ns) params.set('namespaces', ns)
      params.set('include', section)
      if (pageParam) {
        params.set(section === 'registrations' ? 'registrationsCursor' : 'cursor', pageParam)
      }
      return guard(() => fetchJSON<SveltosOverview>(`/sveltos/overview?${params.toString()}`, signal))
    },
    getNextPageParam: lastPage => {
      const page = section === 'registrations' ? lastPage.registrationsPage : lastPage.profilesPage
      return page?.hasMore && page.nextCursor ? page.nextCursor : undefined
    },
    enabled: (options?.enabled ?? true) && support !== 'unsupported',
    staleTime: 30_000,
    refetchInterval: options?.refetchInterval ?? 120_000,
    retry: retrySveltosQuery,
  })

  const data = useMemo<SveltosOverview | undefined>(() => {
    const pages = query.data?.pages
    if (!pages?.length) return undefined
    const latest = pages[pages.length - 1]
    if (section === 'registrations') {
      const registrations = dedupeItems(
        pages.flatMap((page): SveltosRegistrationOverview[] => page.registrations ?? []),
        row => sveltosClusterKey(row.ref),
      )
      const hasMore = Boolean(latest.registrationsPage?.hasMore)
      return {
        ...latest,
        registrations,
        truncated: hasMore || Boolean(latest.truncated),
        registrationsTruncated: hasMore || Boolean(latest.registrationsTruncated),
      }
    }
    const profiles = dedupeItems(
      pages.flatMap((page): SveltosProfileOverview[] => page.profiles ?? []),
      row => `${row.kind}/${row.namespace}/${row.name}`,
    )
    const hasMore = Boolean(latest.profilesPage?.hasMore)
    return {
      ...latest,
      profiles,
      truncated: hasMore || Boolean(latest.truncated),
    }
  }, [query.data?.pages, section])

  const loadMore = useCallback(() => {
    if (query.isFetchingNextPage || !query.hasNextPage) return
    return query.fetchNextPage()
  }, [query])

  const refresh = useCallback(() => {
    setWriteRefreshFailure(null)
    trimInfinitePages(queryClient, queryKey)
    return query.refetch()
  }, [query, queryClient, queryKey])

  const refreshProfileAfterWrite = useCallback(
    async (written: { kind: string; namespace: string; name: string; outcomeMessage: string }) => {
      const requestScope = scopeKeyRef.current
      refreshAbortRef.current?.abort()
      const controller = new AbortController()
      refreshAbortRef.current = controller
      setWriteRefreshFailure(null)
      const overviewPrefix = ['sveltos', 'overview', base] as const
      const detailPrefix = ['sveltos', 'profile', base, written.kind, written.namespace, written.name] as const
      try {
        const params = new URLSearchParams()
        if (ns && (written.kind.toLowerCase() === 'clusterprofile' || written.kind.toLowerCase() === 'clusterprofiles')) {
          params.set('namespaces', ns)
        }
        const fresh = await guard(() =>
          fetchSveltosProfileLiveReadback(written.kind, written.namespace, written.name, params, controller.signal),
        )
        if (controller.signal.aborted || scopeKeyRef.current !== requestScope) return
        await Promise.all([
          queryClient.cancelQueries({ queryKey: overviewPrefix }),
          queryClient.cancelQueries({ queryKey: detailPrefix }),
        ])
        if (controller.signal.aborted || scopeKeyRef.current !== requestScope) return
        settleSveltosOverviewProfileRow(queryClient, { apiBase: base, namespaces: ns, connectionId }, fresh)
        void queryClient.invalidateQueries({ queryKey: overviewPrefix, refetchType: 'none' })
        void queryClient.invalidateQueries({ queryKey: detailPrefix, refetchType: 'none' })
      } catch (err) {
        if (controller.signal.aborted || scopeKeyRef.current !== requestScope) return
        setWriteRefreshFailure({
          scopeKey: requestScope,
          failure: {
            outcomeMessage: written.outcomeMessage,
            errorMessage: err instanceof Error ? err.message : 'Could not refresh profile details.',
          },
        })
      } finally {
        if (refreshAbortRef.current === controller) {
          refreshAbortRef.current = null
        }
      }
    },
    [base, connectionId, guard, ns, queryClient],
  )

  const loadMoreError = query.isFetchNextPageError ? query.error : null
  const error = query.isFetchNextPageError ? null : query.error
  const activeWriteRefreshFailure =
    writeRefreshFailure && writeRefreshFailure.scopeKey === scopeKey ? writeRefreshFailure.failure : null

  return {
    ...query,
    data,
    error,
    isError: Boolean(error),
    loadMoreError,
    fetchNextPage: loadMore,
    refetch: refresh,
    refreshProfileAfterWrite,
    writeRefreshFailure: activeWriteRefreshFailure,
    support,
    upgrade,
  }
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

export interface SveltosWriteRefreshFailure {
  outcomeMessage: string
  errorMessage: string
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
  const connectionId = useCurrentConnectionId(base)
  const isClusterScoped = kind.toLowerCase() === 'clusterprofile' || kind.toLowerCase() === 'clusterprofiles'
  const ns = isClusterScoped && params.namespaces?.length ? [...params.namespaces].sort().join(',') : ''
  const targetApiKey = parseSveltosTargetParam(params.target)?.apiKey ?? ''
  const limit = params.limit ?? 50
  const trimmedQ = params.q?.trim() ?? ''
  const state = params.state ?? ''

  const queryKey = useMemo(
    () => [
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
      ...(connectionId ? [connectionId] : []),
      ...gatedKey,
    ] as const,
    [base, kind, namespace, name, ns, targetApiKey, limit, trimmedQ, state, connectionId, gatedKey],
  )

  const removalQueryKey = useMemo(
    () => [
      'sveltos',
      'profile-removal-previews',
      base,
      kind,
      namespace,
      name,
      ns,
      ...(connectionId ? [connectionId] : []),
      ...gatedKey,
    ] as const,
    [base, kind, namespace, name, ns, connectionId, gatedKey],
  )

  const scopeKey = `${base}|${connectionId ?? ''}|${kind}|${namespace}|${name}|${ns}|${targetApiKey}|${limit}|${trimmedQ}|${state}`
  const scopeKeyRef = useRef(scopeKey)
  scopeKeyRef.current = scopeKey
  const refreshAbortRef = useRef<AbortController | null>(null)
  const [writeRefreshFailure, setWriteRefreshFailure] = useState<{
    scopeKey: string
    failure: SveltosWriteRefreshFailure
  } | null>(null)

  useEffect(() => {
    return () => {
      refreshAbortRef.current?.abort()
      refreshAbortRef.current = null
    }
  }, [scopeKey])

  const buildSearchParams = useCallback(
    (extra?: { cursor?: string; refresh?: boolean }) => {
      const search = new URLSearchParams()
      if (ns) search.set('namespaces', ns)
      if (targetApiKey) search.set('target', targetApiKey)
      if (extra?.cursor) search.set('cursor', extra.cursor)
      if (limit !== 50) search.set('limit', String(limit))
      if (trimmedQ) search.set('q', trimmedQ)
      if (state) search.set('state', state)
      if (extra?.refresh) search.set('refresh', '1')
      return search
    },
    [limit, ns, state, targetApiKey, trimmedQ],
  )

  const query = useInfiniteQuery<
    SveltosProfileDetail,
    Error,
    InfiniteData<SveltosProfileDetail, string | undefined>,
    typeof queryKey,
    string | undefined
  >({
    queryKey,
    initialPageParam: undefined,
    queryFn: async ({ signal, pageParam }) => {
      const search = buildSearchParams(pageParam ? { cursor: pageParam } : undefined)
      const qs = search.toString()
      const path = sveltosProfileApiPath(kind, namespace, name)
      const result = await guard(() => fetchJSON<SveltosProfileDetail>(`${path}${qs ? `?${qs}` : ''}`, signal))
      if (!pageParam && queryClient.getQueryData(removalQueryKey)) {
        queryClient.removeQueries({ queryKey: removalQueryKey, exact: true })
      }
      return result
    },
    getNextPageParam: lastPage =>
      lastPage.targets.hasMore && lastPage.targets.nextCursor ? lastPage.targets.nextCursor : undefined,
    enabled: (options?.enabled ?? true) && Boolean(kind && name) && support !== 'unsupported',
    staleTime: 15_000,
    refetchInterval: options?.refetchInterval !== undefined ? options.refetchInterval : 120_000,
    ...(options?.refetchOnMount !== undefined ? { refetchOnMount: options.refetchOnMount } : {}),
    placeholderData: (prev, prevQuery) =>
      prevQuery?.queryKey[2] === base &&
      prevQuery?.queryKey[3] === kind &&
      prevQuery?.queryKey[4] === namespace &&
      prevQuery?.queryKey[5] === name &&
      prevQuery?.queryKey[6] === ns &&
      (!connectionId || prevQuery?.queryKey[11] === connectionId)
        ? prev
        : undefined,
    retry: retrySveltosQuery,
  })

  const { detail, targets, targetsTotal, pageReset } = useMemo(() => {
    const pages = query.data?.pages
    if (!pages?.length) {
      return { detail: undefined, targets: [] as SveltosTargetDetail[], targetsTotal: 0, pageReset: false }
    }
    const active = activePagesSinceReset(pages, page => Boolean(page.targets.pageReset))
    const latest = active[active.length - 1]
    const mergedTargets = dedupeItems(
      active.flatMap(page => page.targets.items),
      item => sveltosClusterKey(item.ref),
    )
    return {
      detail: latest,
      targets: mergedTargets,
      targetsTotal: latest.targets.total,
      pageReset: Boolean(latest.targets.pageReset),
    }
  }, [query.data?.pages])

  const firstRemovalCursor = detail?.removalPreviewsCursor || undefined
  const firstRemovalCursorRef = useRef<string | undefined>(firstRemovalCursor)
  firstRemovalCursorRef.current = firstRemovalCursor

  const removalQuery = useInfiniteQuery<
    SveltosProfileDetail,
    Error,
    InfiniteData<SveltosProfileDetail, string | undefined>,
    typeof removalQueryKey,
    string | undefined
  >({
    queryKey: removalQueryKey,
    initialPageParam: undefined,
    queryFn: ({ signal, pageParam }) => {
      const cursorToken = pageParam ?? firstRemovalCursorRef.current
      const search = new URLSearchParams()
      if (ns) search.set('namespaces', ns)
      if (cursorToken) search.set('removalPreviewsCursor', cursorToken)
      search.set('limit', '1')
      const path = sveltosProfileApiPath(kind, namespace, name)
      return guard(() => fetchJSON<SveltosProfileDetail>(`${path}?${search.toString()}`, signal))
    },
    getNextPageParam: lastPage => lastPage.removalPreviewsCursor || undefined,
    enabled: false,
    staleTime: 15_000,
    retry: retrySveltosQuery,
  })

  const { removalPreviews, removalPreviewsTotal, removalPreviewsTruncated, hasMoreRemovalPreviews } = useMemo(() => {
    const baseItems = detail?.removalPreviews ?? []
    const extraPages = removalQuery.data?.pages ?? []
    const merged = dedupeItems(
      [...baseItems, ...extraPages.flatMap(page => page.removalPreviews ?? [])],
      item => sveltosClusterKey(item.ref),
    )
    const latestRemoval = extraPages[extraPages.length - 1] ?? detail
    const total = latestRemoval?.removalPreviewsTotal ?? merged.length
    const hasMore = extraPages.length > 0
      ? Boolean(removalQuery.hasNextPage)
      : Boolean(firstRemovalCursor)
    const truncated = Boolean(latestRemoval?.removalPreviewsTruncated) || hasMore
    return {
      removalPreviews: merged,
      removalPreviewsTotal: total,
      removalPreviewsTruncated: truncated,
      hasMoreRemovalPreviews: hasMore,
    }
  }, [detail, firstRemovalCursor, removalQuery.data?.pages, removalQuery.hasNextPage])

  const loadMore = useCallback(() => {
    if (query.isPlaceholderData || query.isFetchingNextPage || !query.hasNextPage) return
    return query.fetchNextPage()
  }, [query])

  const fetchMoreRemovalPreviews = useCallback(() => {
    if (query.isPlaceholderData || removalQuery.isFetching) return
    if (!removalQuery.data?.pages.length) {
      if (!firstRemovalCursorRef.current) return
      return removalQuery.refetch()
    }
    if (!removalQuery.hasNextPage) return
    return removalQuery.fetchNextPage()
  }, [query.isPlaceholderData, removalQuery])

  const reloadPages = useCallback(() => {
    setWriteRefreshFailure(null)
    trimInfinitePages(queryClient, queryKey)
    queryClient.removeQueries({ queryKey: removalQueryKey, exact: true })
    return query.refetch()
  }, [query, queryClient, queryKey, removalQueryKey])

  const refreshAfterWrite = useCallback(
    async (written: { outcomeMessage: string }) => {
      const requestScope = scopeKeyRef.current
      refreshAbortRef.current?.abort()
      const controller = new AbortController()
      refreshAbortRef.current = controller
      setWriteRefreshFailure(null)
      try {
        const fresh = await guard(() =>
          fetchSveltosProfileLiveReadback(kind, namespace, name, buildSearchParams({ refresh: true }), controller.signal),
        )
        if (controller.signal.aborted || scopeKeyRef.current !== requestScope) return
        await queryClient.cancelQueries({ queryKey })
        if (controller.signal.aborted || scopeKeyRef.current !== requestScope) return
        void queryClient.invalidateQueries({
          queryKey: ['sveltos', 'profile', base, kind, namespace, name],
          refetchType: 'none',
        })
        queryClient.removeQueries({ queryKey: removalQueryKey, exact: true })
        queryClient.setQueryData<InfiniteData<SveltosProfileDetail, string | undefined>>(queryKey, {
          pages: [fresh],
          pageParams: [undefined],
        })
        settleSveltosOverviewProfileRow(queryClient, { apiBase: base, namespaces: ns, connectionId }, fresh)
        void queryClient.invalidateQueries({ queryKey: ['sveltos', 'overview', base], refetchType: 'none' })
      } catch (err) {
        if (controller.signal.aborted || scopeKeyRef.current !== requestScope) return
        setWriteRefreshFailure({
          scopeKey: requestScope,
          failure: {
            outcomeMessage: written.outcomeMessage,
            errorMessage: err instanceof Error ? err.message : 'Could not refresh profile details.',
          },
        })
      } finally {
        if (refreshAbortRef.current === controller) {
          refreshAbortRef.current = null
        }
      }
    },
    [base, buildSearchParams, connectionId, guard, kind, name, namespace, ns, queryClient, queryKey, removalQueryKey],
  )

  const loadMoreError = query.isFetchNextPageError ? query.error : null
  const error = query.isFetchNextPageError ? null : query.error
  const removalPreviewsLoadMoreError =
    removalQuery.isFetchNextPageError || removalQuery.isError ? removalQuery.error : null
  const activeWriteRefreshFailure =
    writeRefreshFailure && writeRefreshFailure.scopeKey === scopeKey ? writeRefreshFailure.failure : null

  return {
    ...query,
    error,
    isError: Boolean(error),
    loadMoreError,
    detail,
    targets,
    targetsTotal,
    fetchNextPage: loadMore,
    hasNextPage: Boolean(query.hasNextPage),
    isFetchingNextPage: query.isFetchingNextPage,
    removalPreviews,
    removalPreviewsTotal,
    removalPreviewsTruncated,
    hasMoreRemovalPreviews,
    fetchMoreRemovalPreviews,
    isFetchingMoreRemovalPreviews: removalQuery.isFetching,
    removalPreviewsLoadMoreError,
    support,
    upgrade,
    pageReset,
    reloadPages,
    refreshAfterWrite,
    writeRefreshFailure: activeWriteRefreshFailure,
  }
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
