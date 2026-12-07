import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from 'react'
import { keepPreviousData, useInfiniteQuery, useQuery, useQueryClient, type InfiniteData, type QueryClient } from '@tanstack/react-query'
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
import { subscribeConnectionChange, useCurrentConnectionId } from './connectionBinding'
import { isRadarFeatureUnsupported, shouldRetryRadarQuery } from './radarFeatures'

export interface PendingSveltosPauseWrite {
  writtenVersion: string
  paused: boolean
  staleVersions: readonly string[]
}

export const MAX_PENDING_PAUSE_WRITES = 64

interface PendingPauseEntry {
  apiBase: string
  connectionId: string | undefined
  value: PendingSveltosPauseWrite
}

interface PendingPauseStore {
  entries: Map<string, PendingPauseEntry>
  listeners: Set<() => void>
  notify: () => void
  clear: () => void
  evictRetiredConnection: (apiBase: string, nextConnectionId: string | undefined) => void
}

const pendingPauseStores = new WeakMap<QueryClient, PendingPauseStore>()
// Only non-empty stores stay in this set so retired QueryClients can be GC'd.
const activePendingPauseStores = new Set<PendingPauseStore>()

subscribeConnectionChange((base, nextConnectionId) => {
  for (const store of [...activePendingPauseStores]) {
    if (base === undefined) {
      store.clear()
    } else {
      store.evictRetiredConnection(base, nextConnectionId)
    }
  }
})

function normalizePendingBase(apiBase: string): string {
  return apiBase.replace(/\/+$/, '')
}

function pendingPauseKey(apiBase: string, connectionId: string | undefined, profileKey: string): string {
  return `${normalizePendingBase(apiBase)}\0${connectionId ?? ''}\0${profileKey}`
}

function getPendingPauseStore(client: QueryClient): PendingPauseStore {
  let store = pendingPauseStores.get(client)
  if (!store) {
    const entries = new Map<string, PendingPauseEntry>()
    const listeners = new Set<() => void>()
    const notify = () => {
      listeners.forEach(listener => listener())
    }
    store = {
      entries,
      listeners,
      notify,
      clear: () => {
        if (entries.size === 0) return
        entries.clear()
        activePendingPauseStores.delete(store!)
        notify()
      },
      evictRetiredConnection: (apiBase, nextConnectionId) => {
        const normalized = normalizePendingBase(apiBase)
        let changed = false
        for (const [key, entry] of entries) {
          if (entry.apiBase === normalized && entry.connectionId !== nextConnectionId) {
            entries.delete(key)
            changed = true
          }
        }
        if (entries.size === 0) activePendingPauseStores.delete(store!)
        if (changed) notify()
      },
    }
    pendingPauseStores.set(client, store)
    client.getQueryCache().subscribe(event => {
      if (event.type === 'removed' && client.getQueryCache().getAll().length === 0) {
        store!.clear()
      }
    })
  }
  return store
}

export function sveltosPauseOverlayProfileKey(profile: { uid?: string; kind: string; namespace: string; name: string }): string {
  return profile.uid || `${profile.kind}/${profile.namespace}/${profile.name}`
}

export function isSveltosResourceVersionAtLeast(
  currentVersion: string | undefined,
  writtenVersion: string,
  staleVersions: readonly string[] = [],
): boolean {
  if (!currentVersion) return false
  if (currentVersion === writtenVersion) return true
  if (/^\d+$/.test(currentVersion) && /^\d+$/.test(writtenVersion)) {
    return BigInt(currentVersion) >= BigInt(writtenVersion)
  }
  return !staleVersions.includes(currentVersion)
}

export function recordPendingSveltosPauseWrite(
  client: QueryClient,
  apiBase: string,
  connectionId: string | undefined,
  profileKey: string,
  previousVersion: string,
  updated: { resourceVersion: string; paused: boolean },
): void {
  if (!profileKey || !updated.resourceVersion) return
  const store = getPendingPauseStore(client)
  const normalizedBase = normalizePendingBase(apiBase)
  const key = pendingPauseKey(normalizedBase, connectionId, profileKey)
  const existing = store.entries.get(key)?.value
  const stale = new Set(existing?.staleVersions ?? [])
  if (previousVersion && previousVersion !== updated.resourceVersion) {
    stale.add(previousVersion)
  }
  // Delete before re-inserting so Map order tracks recency for cap eviction.
  store.entries.delete(key)
  store.entries.set(key, {
    apiBase: normalizedBase,
    connectionId,
    value: {
      writtenVersion: updated.resourceVersion,
      paused: updated.paused,
      staleVersions: [...stale],
    },
  })
  while (store.entries.size > MAX_PENDING_PAUSE_WRITES) {
    const oldestKey = store.entries.keys().next().value
    if (oldestKey === undefined) break
    store.entries.delete(oldestKey)
  }
  activePendingPauseStores.add(store)
  store.notify()
}

export function getPendingSveltosPauseWrite(
  client: QueryClient,
  apiBase: string,
  connectionId: string | undefined,
  profileKey: string | undefined,
): PendingSveltosPauseWrite | undefined {
  if (!profileKey) return undefined
  return pendingPauseStores.get(client)?.entries.get(pendingPauseKey(apiBase, connectionId, profileKey))?.value
}

export function usePendingSveltosPauseWrite(
  apiBase: string,
  connectionId: string | undefined,
  profileKey: string | undefined,
): PendingSveltosPauseWrite | undefined {
  const queryClient = useQueryClient()
  const store = getPendingPauseStore(queryClient)
  const subscribe = useCallback(
    (listener: () => void) => {
      store.listeners.add(listener)
      return () => { store.listeners.delete(listener) }
    },
    [store],
  )
  const getSnapshot = useCallback(
    () => (profileKey ? store.entries.get(pendingPauseKey(apiBase, connectionId, profileKey))?.value : undefined),
    [store, apiBase, connectionId, profileKey],
  )
  return useSyncExternalStore(subscribe, getSnapshot, () => undefined)
}

export function resetPendingSveltosPauseWritesForTest(): void {
  for (const store of [...activePendingPauseStores]) {
    store.clear()
  }
}

// Applies the pending pause annotation state without splicing the newer
// resourceVersion onto older detail facts, and keeps targets, coverage, and
// paging cursors untouched.
export function applyPendingPauseOverlay(
  page: SveltosProfileDetail,
  pending: PendingSveltosPauseWrite | undefined,
): SveltosProfileDetail {
  if (!pending || isSveltosResourceVersionAtLeast(page.resourceVersion, pending.writtenVersion, pending.staleVersions)) {
    return page
  }
  const annotations = { ...page.annotations }
  if (pending.paused) annotations[SVELTOS_PAUSE_ANNOTATION] ??= 'true'
  else delete annotations[SVELTOS_PAUSE_ANNOTATION]

  let paused = page.paused
  let pauseState: SveltosPauseState = page.pauseState
  let reconciliationLabel = page.reconciliationLabel

  if (pending.paused !== page.pauseAnnotationPresent) {
    if (pending.paused) {
      paused = true
      if (page.pauseState === 'resume-requested') {
        pauseState = 'paused'
        reconciliationLabel = 'Paused'
      } else if (page.pauseState !== 'suspended') {
        if (page.kind === 'Profile') {
          pauseState = 'paused'
          reconciliationLabel = 'Paused'
        } else {
          pauseState = 'pause-requested'
          reconciliationLabel = 'Pause requested'
        }
      }
    } else if (page.pauseState === 'paused') {
      if (page.specSummary.suspensionReason) {
        paused = true
        pauseState = 'resume-requested'
        reconciliationLabel = 'Resume requested'
      } else {
        paused = false
        pauseState = 'active'
        reconciliationLabel = undefined
      }
    } else if (page.pauseState !== 'suspended') {
      paused = false
      pauseState = 'active'
      reconciliationLabel = undefined
    }
  }

  return {
    ...page,
    annotations,
    pauseAnnotationPresent: pending.paused,
    paused,
    pauseState,
    reconciliationLabel,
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
  options?: { enabled?: boolean; refetchInterval?: number | false; refetchOnMount?: boolean | 'always' },
) {
  const { support, guard, gatedKey, upgrade } = useRadarFeature('sveltosDelivery')
  const base = getApiBase()
  const connectionId = useCurrentConnectionId(base)
  const isClusterScoped = kind.toLowerCase() === 'clusterprofile' || kind.toLowerCase() === 'clusterprofiles'
  const ns = isClusterScoped && params.namespaces?.length ? [...params.namespaces].sort().join(',') : ''
  const targetApiKey = parseSveltosTargetParam(params.target)?.apiKey ?? ''
  const limit = params.limit ?? 50
  const trimmedQ = params.q?.trim() ?? ''
  const state = params.state ?? ''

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
    InfiniteData<SveltosProfileDetail, number>,
    readonly unknown[],
    number
  >({
    queryKey,
    initialPageParam: 0,
    queryFn: async ({ pageParam, signal }) => {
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

  const latestPage = query.data?.pages[query.data.pages.length - 1]
  const profileKey = latestPage ? sveltosPauseOverlayProfileKey(latestPage) : undefined
  const pending = usePendingSveltosPauseWrite(base, connectionId, profileKey)
  const data = useMemo(() => {
    if (!query.data || !pending) return query.data
    return {
      ...query.data,
      pages: query.data.pages.map(page => applyPendingPauseOverlay(page, pending)),
    }
  }, [query.data, pending])

  return { ...query, data, support, upgrade }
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

export function useSveltosProfileExplain(
  kind: string,
  namespace: string,
  name: string,
  explainApiKeys: readonly string[],
  options?: { enabled?: boolean },
) {
  const { support, guard, gatedKey, upgrade } = useRadarFeature('sveltosTargeting')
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
  const { support, guard, gatedKey, upgrade } = useRadarFeature('sveltosTargeting')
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
  const { support, guard, gatedKey, upgrade } = useRadarFeature('sveltosTargeting')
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
