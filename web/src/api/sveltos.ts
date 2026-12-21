import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  keepPreviousData,
  useInfiniteQuery,
  useMutation,
  useQuery,
  useQueryClient,
  type InfiniteData,
  type QueryClient,
} from '@tanstack/react-query'
import {
  SVELTOS_CONFIG_GROUP,
  applySveltosPauseReadback,
  sveltosPauseOutcomeMessage,
  parseSveltosTargetParam,
  sveltosClusterApiPath,
  sveltosClusterKey,
  mergeSveltosTargetPages,
  sveltosProfileApiPath,
} from '@skyhook-io/k8s-ui'
import type {
  SveltosClusterDetail,
  SveltosOverview,
  SveltosPauseOutcome,
  SveltosProfileDetail,
  SveltosProfilePlan,
  SveltosProfileTargeting,
  SveltosProfileCandidates,
  SveltosProfileSummary,
  SveltosRegistrationRow,
  SveltosTargetState,
} from '@skyhook-io/k8s-ui/types/sveltos'
import { ApiError, apiFetch, fetchJSON, isStillLoadingError, isUnretryableReadError, resourceQueryOptions, useRadarFeature } from './client'
import { apiUrl, getApiBase } from './config'
import { connectionHeaderValue, connectionHeaders, useCurrentConnectionId } from './connectionBinding'
import { httpStatusMessage, markShownInline, readErrorResponse } from './httpErrors'
import { showApiNotice, showApiSuccess } from '../components/ui/Toast'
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
 * explicit refresh makes one page-0 read instead of replaying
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

export interface SveltosProfilePauseOptions {
  hasExplicitApiBase: boolean
  /** Called when a pause/resume write succeeds, even if the dialog unmounts before completion. */
  onWritten?: (result: SveltosPauseOutcome) => void
  /** Called when the write is refused because the profile changed, so a host can reload its own copy. */
  onConflict?: () => void
}

export function useSveltosProfilePause(pause: boolean, hookOptions: SveltosProfilePauseOptions) {
  const queryClient = useQueryClient()
  const { hasExplicitApiBase } = hookOptions
  const { guard } = useRadarFeature('sveltos', { enabled: !hasExplicitApiBase })
  const onWrittenRef = useRef(hookOptions.onWritten)
  onWrittenRef.current = hookOptions.onWritten
  const onConflictRef = useRef(hookOptions.onConflict)
  onConflictRef.current = hookOptions.onConflict
  const reloadProfile = (apiBase: string, kind: string, namespace: string, name: string, refetchType: 'none' | 'active' = 'active') => {
    for (const queryKey of [['sveltos', 'profile', apiBase, kind, namespace, name], ['sveltos', 'overview', apiBase]]) {
      if (refetchType === 'active') trimInfinitePages(queryClient, queryKey)
      void queryClient.invalidateQueries({ queryKey, refetchType })
    }
    if (apiBase === getApiBase()) {
      const rawKey = resourceQueryOptions(kind, namespace, name, SVELTOS_CONFIG_GROUP).queryKey
      void queryClient.invalidateQueries({ queryKey: rawKey, exact: true })
    }
  }
  return useMutation({
    mutationFn: async (vars: {
      kind: 'clusterprofiles' | 'profiles'
      namespace: string
      name: string
      uid: string
      generation?: number
      apiBase: string
      connectionId: string | undefined
    }): Promise<SveltosPauseOutcome> => {
      const { kind, namespace, name, uid, generation, apiBase, connectionId } = vars
      const path = `${sveltosProfileApiPath(kind, namespace || '_', name)}/${pause ? 'pause' : 'resume'}`
      const post = async () => {
        const response = await apiFetch(
          apiUrl(path, apiBase),
          {
            method: 'POST',
            headers: { 'Content-Type': 'application/json', ...connectionHeaders(connectionId) },
            body: JSON.stringify(pause ? { uid } : { uid, generation }),
          },
          { connectionId },
        )
        if (!response.ok) {
          const { body, unknownRoute } = await readErrorResponse(response)
          throw new ApiError(
            body.error || httpStatusMessage(response.status, response.statusText),
            response.status,
            body,
            { unknownRoute },
          )
        }
        return response.json() as Promise<SveltosPauseOutcome>
      }
      const updated = await (hasExplicitApiBase ? post() : guard(post))

      const sameTarget = (hasExplicitApiBase || getApiBase() === apiBase) &&
        connectionHeaderValue(apiBase) === connectionId

      if (updated.pauseAnnotationPresent !== pause) {
        if (sameTarget) reloadProfile(apiBase, kind, namespace, name)
        const error = new Error(pause
          ? 'Kubernetes returned the profile without the pause annotation.'
          : 'Kubernetes returned the profile with the pause annotation still set.')
        markShownInline(error)
        throw error
      }

      if (sameTarget) reloadProfile(apiBase, kind, namespace, name, onWrittenRef.current ? 'none' : 'active')
      return updated
    },
    onSuccess: (result) => {
      if (result.outcome === 'already_in_desired_state') {
        showApiNotice(sveltosPauseOutcomeMessage(pause, result.outcome), undefined, 'info')
      } else {
        showApiSuccess(sveltosPauseOutcomeMessage(pause, result.outcome))
      }
      onWrittenRef.current?.(result)
    },
    onError: (error, { kind, namespace, name, apiBase }) => {
      if (!(error instanceof ApiError) || error.status !== 409) return
      reloadProfile(apiBase, kind, namespace, name)
      onConflictRef.current?.()
    },
    meta: {
      errorMessage: pause ? 'Could not pause the profile' : 'Could not resume the profile',
    },
  })
}

export function fetchSveltosProfileLiveReadback(
  kind: string,
  namespace: string,
  name: string,
  params?: URLSearchParams,
  signal?: AbortSignal,
  apiBase?: string,
): Promise<SveltosProfileDetail> {
  const search = params ? new URLSearchParams(params) : new URLSearchParams()
  search.set('refresh', '1')
  const path = sveltosProfileApiPath(kind, namespace, name)
  return fetchJSON<SveltosProfileDetail>(`${path}?${search.toString()}`, signal, apiBase)
}

function sveltosOverviewKey(
  base: string, namespaces: string, section: SveltosOverviewSection, connectionId: string | undefined, gatedKey: readonly string[],
) {
  return ['sveltos', 'overview', base, namespaces, section, ...(connectionId ? [connectionId] : []), ...gatedKey] as const
}

async function settleSveltosOverviewProfileRow(
  queryClient: Pick<QueryClient, 'getQueryData' | 'setQueriesData' | 'invalidateQueries'>,
  queryKey: ReturnType<typeof sveltosOverviewKey>,
  fresh: SveltosProfileDetail,
): Promise<void> {
  const cached = queryClient.getQueryData<InfiniteData<SveltosOverview>>(queryKey)
  const needsOverviewRead = cached?.pages.some(page => page.profiles?.items.some(row =>
    row.kind === fresh.kind && row.namespace === fresh.namespace && row.name === fresh.name &&
    (row.uid !== fresh.uid || row.generation !== fresh.generation ||
      row.delivery?.scope !== 'all' || fresh.delivery.scope !== 'all'),
  ))
  if (needsOverviewRead) {
    await queryClient.invalidateQueries({ queryKey, exact: true, refetchType: 'all' }, { throwOnError: true })
    return
  }
  queryClient.setQueriesData<InfiniteData<SveltosOverview, string | undefined>>(
    { queryKey, exact: true },
    data => {
      if (!data) return data
      let changed = false
      const pages = data.pages.map(page => {
        if (!page.profiles?.items.length) return page
        let pageChanged = false
        const profiles = page.profiles.items.map(p => {
          const updated = applySveltosPauseReadback(p, fresh)
          pageChanged ||= updated !== p
          return updated
        })
        if (!pageChanged) return page
        changed = true
        return { ...page, profiles: { ...page.profiles, items: profiles } }
      })
      return changed ? { ...data, pages } : data
    },
  )
  void queryClient.invalidateQueries({ queryKey, exact: true, refetchType: 'none' })
}

export function useSveltosWriteReadback(scopeKey: string) {
  const scopeKeyRef = useRef(scopeKey)
  scopeKeyRef.current = scopeKey
  const abortRef = useRef<AbortController | null>(null)
  const [failure, setFailure] = useState<{ scope: string; detail: SveltosWriteRefreshFailure } | null>(null)

  useEffect(() => () => {
    abortRef.current?.abort()
    abortRef.current = null
  }, [scopeKey])

  const clearWriteRefreshFailure = useCallback(() => setFailure(null), [])
  const runReadback = useCallback(async (
    outcomeMessage: string,
    refresh: (signal: AbortSignal, isCurrent: () => boolean) => Promise<void>,
  ) => {
    const scope = scopeKeyRef.current
    abortRef.current?.abort()
    const controller = new AbortController()
    abortRef.current = controller
    setFailure(null)
    const isCurrent = () => !controller.signal.aborted && scopeKeyRef.current === scope
    try {
      await refresh(controller.signal, isCurrent)
    } catch (err) {
      if (isCurrent()) {
        setFailure({
          scope,
          detail: {
            outcomeMessage,
            errorMessage: err instanceof Error ? err.message : 'Could not refresh profile details.',
          },
        })
      }
    } finally {
      if (abortRef.current === controller) abortRef.current = null
    }
  }, [])

  return {
    runReadback,
    clearWriteRefreshFailure,
    writeRefreshFailure: failure?.scope === scopeKey ? failure.detail : null,
  }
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
    () => sveltosOverviewKey(base, ns, section, connectionId, gatedKey),
    [base, ns, section, connectionId, gatedKey],
  )
  const scopeKey = `${base}|${connectionId ?? ''}|${ns}|${section}`
  const { runReadback, clearWriteRefreshFailure, writeRefreshFailure } = useSveltosWriteReadback(scopeKey)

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
        params.set(section === 'registrations' ? 'registrationsCursor' : 'profilesCursor', pageParam)
      }
      return guard(() => fetchJSON<SveltosOverview>(`/sveltos/overview?${params.toString()}`, signal))
    },
    getNextPageParam: lastPage => {
      const page = section === 'registrations' ? lastPage.registrations : lastPage.profiles
      return page?.nextCursor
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
        pages.flatMap((page): SveltosRegistrationRow[] => page.registrations?.items ?? []),
        row => sveltosClusterKey(row.ref),
      )

      return {
        ...latest,
        registrations: latest.registrations && { ...latest.registrations, items: registrations },
      }
    }
    const profiles = dedupeItems(
      pages.flatMap((page): SveltosProfileSummary[] => page.profiles?.items ?? []),
      row => `${row.kind}/${row.namespace}/${row.name}`,
    )

    return {
      ...latest,
      profiles: latest.profiles && { ...latest.profiles, items: profiles },
    }
  }, [query.data?.pages, section])

  const loadMore = useCallback(() => {
    if (query.isFetchingNextPage || !query.hasNextPage) return
    return query.fetchNextPage()
  }, [query])

  const refresh = useCallback(() => {
    clearWriteRefreshFailure()
    trimInfinitePages(queryClient, queryKey)
    return query.refetch()
  }, [clearWriteRefreshFailure, query, queryClient, queryKey])

  const refreshProfileAfterWrite = useCallback(
    async (written: { kind: string; namespace: string; name: string; outcomeMessage: string }) => {
      if (section !== 'profiles') return
      await runReadback(written.outcomeMessage, async (signal, isCurrent) => {
        const params = new URLSearchParams()
        if (ns && (written.kind.toLowerCase() === 'clusterprofile' || written.kind.toLowerCase() === 'clusterprofiles')) {
          params.set('namespaces', ns)
        }
        const fresh = await guard(() =>
          fetchSveltosProfileLiveReadback(written.kind, written.namespace, written.name, params, signal, base),
        )
        if (!isCurrent()) return
        await queryClient.cancelQueries({ queryKey, exact: true })
        if (!isCurrent()) return
        await settleSveltosOverviewProfileRow(queryClient, queryKey, fresh)
      })
    },
    [base, guard, ns, queryClient, queryKey, runReadback, section],
  )

  const loadMoreError = query.isFetchNextPageError ? query.error : null
  const error = query.isFetchNextPageError ? null : query.error

  return {
    ...query,
    data,
    error,
    isError: Boolean(error),
    loadMoreError,
    fetchNextPage: loadMore,
    refetch: refresh,
    refreshProfileAfterWrite,
    writeRefreshFailure,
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

function sveltosProfileNamespaceKey(kind: string, namespaces: string[] = []): string {
  return /^clusterprofiles?$/i.test(kind) ? [...namespaces].sort().join(',') : ''
}

export function useSveltosProfileDetail(
  kind: string,
  namespace: string,
  name: string,
  params: SveltosProfileDetailParams = {},
  options?: { enabled?: boolean; refetchInterval?: number | false },
) {
  const { support, guard, gatedKey, upgrade } = useRadarFeature('sveltos')
  const queryClient = useQueryClient()
  const base = getApiBase()
  const connectionId = useCurrentConnectionId(base)
  const overviewNamespaces = [...(params.namespaces ?? [])].sort().join(',')
  const ns = sveltosProfileNamespaceKey(kind, params.namespaces)
  const targetApiKey = parseSveltosTargetParam(params.target)?.key ?? ''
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

  const scopeKey = `${base}|${connectionId ?? ''}|${kind}|${namespace}|${name}|${ns}|${targetApiKey}|${limit}|${trimmedQ}|${state}`
  const { runReadback, clearWriteRefreshFailure, writeRefreshFailure } = useSveltosWriteReadback(scopeKey)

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
      return guard(() => fetchJSON<SveltosProfileDetail>(`${path}${qs ? `?${qs}` : ''}`, signal))
    },
    getNextPageParam: lastPage =>
      lastPage.targets?.nextCursor,
    enabled: (options?.enabled ?? true) && Boolean(kind && name) && support !== 'unsupported',
    staleTime: 15_000,
    refetchInterval: options?.refetchInterval !== undefined ? options.refetchInterval : 120_000,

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

  const { detail, targets, targetsTotal, pageReset } = useMemo(
    () => mergeSveltosTargetPages(query.data?.pages),
    [query.data?.pages],
  )

  const loadMore = useCallback(() => {
    if (query.isPlaceholderData || query.isFetchingNextPage || !query.hasNextPage) return
    return query.fetchNextPage()
  }, [query])

  const reloadPages = useCallback(() => {
    clearWriteRefreshFailure()
    trimInfinitePages(queryClient, queryKey)
    return query.refetch()
  }, [clearWriteRefreshFailure, query, queryClient, queryKey])

  const refreshAfterWrite = useCallback(
    async (written: { outcomeMessage: string }) => {
      await runReadback(written.outcomeMessage, async (signal, isCurrent) => {
        const fresh = await guard(() =>
          fetchSveltosProfileLiveReadback(kind, namespace, name, buildSearchParams({ refresh: true }), signal, base),
        )
        if (!isCurrent()) return
        await queryClient.cancelQueries({ queryKey, exact: true })
        if (!isCurrent()) return
        void queryClient.invalidateQueries({
          queryKey: ['sveltos', 'profile', base, kind, namespace, name],
          refetchType: 'none',
        })
        queryClient.setQueryData<InfiniteData<SveltosProfileDetail, string | undefined>>(queryKey, {
          pages: [fresh],
          pageParams: [undefined],
        })
        await settleSveltosOverviewProfileRow(queryClient, sveltosOverviewKey(base, overviewNamespaces, 'profiles', connectionId, gatedKey), fresh)
      })
    },
    [base, buildSearchParams, connectionId, gatedKey, guard, kind, name, namespace, overviewNamespaces, queryClient, queryKey, runReadback],
  )

  const loadMoreError = query.isFetchNextPageError ? query.error : null
  const error = query.isFetchNextPageError ? null : query.error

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
    support,
    upgrade,
    pageReset,
    reloadPages,
    refreshAfterWrite,
    writeRefreshFailure,
  }
}

export function useSveltosTargetEvidence(
  kind: string,
  namespace: string,
  name: string,
  targetParam: string,
  options?: { enabled?: boolean; namespaces?: string[] },
) {
  const base = getApiBase()
  const ns = sveltosProfileNamespaceKey(kind, options?.namespaces)
  const targetApiKey = parseSveltosTargetParam(targetParam)?.key ?? ''

  const query = useQuery<SveltosProfileDetail>({
    queryKey: ['sveltos', 'profile-evidence', base, kind, namespace, name, ns, targetApiKey],
    queryFn: ({ signal }) => {
      const search = new URLSearchParams({ include: 'evidence', target: targetApiKey, limit: '1' })
      if (ns) search.set('namespaces', ns)
      const path = sveltosProfileApiPath(kind, namespace, name)
      return fetchJSON<SveltosProfileDetail>(`${path}?${search.toString()}`, signal)
    },
    enabled: (options?.enabled ?? true) && Boolean(kind && name && targetApiKey),
    staleTime: 15_000,
    refetchInterval: 120_000,
    retry: retrySveltosQuery,
  })

  const target = query.data?.selectedTarget?.target ?? query.data?.selectedTarget?.removalPreview

  return { ...query, target }
}

export function useSveltosPlanOverview(
  kind: string,
  namespace: string,
  name: string,
  options?: { enabled?: boolean; namespaces?: string[] },
) {
  const base = getApiBase()
  const ns = sveltosProfileNamespaceKey(kind, options?.namespaces)

  return useQuery<SveltosProfilePlan>({
    queryKey: ['sveltos', 'profile-plan-overview', base, kind, namespace, name, ns],
    queryFn: ({ signal }) => {
      const search = new URLSearchParams()
      if (ns) search.set('namespaces', ns)
      const path = sveltosProfileApiPath(kind, namespace, name)
      return fetchJSON<SveltosProfilePlan>(`${path}/plan?${search.toString()}`, signal)
    },
    enabled: (options?.enabled ?? true) && Boolean(kind && name),
    staleTime: 15_000,
    refetchInterval: 120_000,
    retry: retrySveltosQuery,
  })
}

export function useSveltosClusterApplied(
  type: 'sveltos' | 'capi',
  namespace: string,
  name: string,
  options?: { enabled?: boolean },
) {
  const base = getApiBase()

  return useQuery<SveltosClusterDetail>({
    queryKey: ['sveltos', 'cluster-applied', base, type, namespace, name],
    queryFn: ({ signal }) =>
      fetchJSON<SveltosClusterDetail>(`${sveltosClusterApiPath(type, namespace, name)}?include=applied`, signal),
    enabled: (options?.enabled ?? true) && Boolean(namespace && name),
    staleTime: 15_000,
    refetchInterval: 120_000,
    retry: retrySveltosQuery,
  })
}

export function useSveltosProfileExplain(
  kind: string,
  namespace: string,
  name: string,
  targetApiKey: string,
  options?: { enabled?: boolean },
) {
  const base = getApiBase()

  return useQuery<SveltosProfileTargeting>({
    queryKey: ['sveltos', 'profile-explain', base, kind, namespace, name, targetApiKey],
    queryFn: ({ signal }) => {
      const search = new URLSearchParams()
      search.set('target', targetApiKey)
      const path = sveltosProfileApiPath(kind, namespace, name)
      return fetchJSON<SveltosProfileTargeting>(`${path}/targeting?${search.toString()}`, signal)
    },
    enabled: (options?.enabled ?? true) && Boolean(kind && name && targetApiKey),
    staleTime: 15_000,
    refetchInterval: 120_000,
    retry: retrySveltosQuery,
  })
}

export function useSveltosProfileExplainCandidates(
  kind: string,
  namespace: string,
  name: string,
  params: { q?: string; namespaces?: string[] } = {},
  options?: { enabled?: boolean },
) {
  const base = getApiBase()
  const ns = sveltosProfileNamespaceKey(kind, params.namespaces)
  const trimmedQ = params.q?.trim() ?? ''

  return useQuery<SveltosProfileCandidates>({
    queryKey: ['sveltos', 'profile-explain-candidates', base, kind, namespace, name, ns, trimmedQ],
    queryFn: ({ signal }) => {
      const search = new URLSearchParams()
      if (ns) search.set('namespaces', ns)
      if (trimmedQ) search.set('q', trimmedQ)
      const path = sveltosProfileApiPath(kind, namespace, name)
      return fetchJSON<SveltosProfileCandidates>(`${path}/targeting/candidates?${search.toString()}`, signal)
    },
    placeholderData: keepPreviousData,
    enabled: (options?.enabled ?? true) && Boolean(kind && name),
    staleTime: 15_000,
    refetchInterval: false,
    retry: retrySveltosQuery,
  })
}
