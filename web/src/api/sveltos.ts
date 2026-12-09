import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { keepPreviousData, useInfiniteQuery, useQuery, useQueryClient, type InfiniteData } from '@tanstack/react-query'
import {
  SVELTOS_PAUSE_ANNOTATION,
  parseSveltosTargetParam,
  sveltosClusterApiPath,
  sveltosClusterKey,
  sveltosProfileApiPath,
  type SveltosCleanupRecord,
  type SveltosClusterDetail,
  type SveltosOverview,
  type SveltosOverviewPage,
  type SveltosPauseState,
  type SveltosProfileDetail,
  type SveltosProfileOverview,
  type SveltosRegistrationOverview,
  type SveltosTargetDetail,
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

const MAX_OVERVIEW_DRAIN_PAGES = 10

function isSameExpectedWrite(
  a: SveltosExpectedProfileWrite | undefined,
  b: SveltosExpectedProfileWrite | undefined,
): boolean {
  if (!a || !b) return false
  return (
    a.kind === b.kind &&
    a.namespace === b.namespace &&
    a.name === b.name &&
    (a.uid ?? '') === (b.uid ?? '') &&
    a.resourceVersion === b.resourceVersion
  )
}

function mergeOverviewProfiles(
  existing: SveltosProfileOverview[],
  incoming: SveltosProfileOverview[] | undefined,
): SveltosProfileOverview[] {
  if (!incoming?.length) return existing
  const seen = new Set(existing.map(p => `${p.kind}/${p.namespace}/${p.name}`))
  const next = [...existing]
  for (const item of incoming) {
    const key = `${item.kind}/${item.namespace}/${item.name}`
    if (seen.has(key)) continue
    seen.add(key)
    next.push(item)
  }
  return next
}

function mergeOverviewRegistrations(
  existing: SveltosRegistrationOverview[],
  incoming: SveltosRegistrationOverview[] | undefined,
): SveltosRegistrationOverview[] {
  if (!incoming?.length) return existing
  const seen = new Set(existing.map(r => sveltosClusterKey(r.ref)))
  const next = [...existing]
  for (const item of incoming) {
    const key = sveltosClusterKey(item.ref)
    if (seen.has(key)) continue
    seen.add(key)
    next.push(item)
  }
  return next
}

function appendExpectedWriteParams(
  params: URLSearchParams,
  expected: SveltosExpectedProfileWrite | undefined,
): void {
  if (!expected?.resourceVersion) return
  params.set('expectedProfile', `${expected.kind}/${expected.namespace || '_'}/${expected.name}`)
  params.set('expectedResourceVersion', expected.resourceVersion)
  if (expected.uid) params.set('expectedUid', expected.uid)
}

function findExpectedProfile(
  profiles: SveltosProfileOverview[] | undefined,
  expected: SveltosExpectedProfileWrite,
): SveltosProfileOverview | undefined {
  if (!profiles) return undefined
  const expectedKind = expected.kind === 'clusterprofiles' ? 'ClusterProfile' : 'Profile'
  return profiles.find(
    p => p.kind === expectedKind && p.namespace === expected.namespace && p.name === expected.name,
  )
}

function preserveAuthoritativeProfile(
  profiles: SveltosProfileOverview[],
  authoritative: SveltosProfileOverview | undefined,
  expected: SveltosExpectedProfileWrite | undefined,
): SveltosProfileOverview[] {
  if (!authoritative || !expected?.resourceVersion) return profiles
  return profiles.map(item => {
    if (
      item.kind === authoritative.kind &&
      item.namespace === authoritative.namespace &&
      item.name === authoritative.name &&
      (!expected.uid || !item.uid || item.uid === expected.uid) &&
      item.resourceVersion !== expected.resourceVersion
    ) {
      return authoritative
    }
    return item
  })
}

function reconcileExpectedWriteOnOverview(
  overview: SveltosOverview,
  expectedKey: readonly string[],
  sentExpected: SveltosExpectedProfileWrite | undefined,
  queryClient: ReturnType<typeof useQueryClient>,
  allowClear: boolean,
): SveltosOverview {
  const current = queryClient.getQueryData<SveltosExpectedProfileWrite>(expectedKey)
  if (!current) return overview
  const satisfied = Boolean(sentExpected && isSameExpectedWrite(current, sentExpected) && overview.expectedSatisfied)
  const item = findExpectedProfile(overview.profiles, current)
  if (item) {
    const uidReplaced = Boolean(current.uid && item.uid && item.uid !== current.uid)
    if (satisfied || uidReplaced || item.resourceVersion === current.resourceVersion) {
      if (allowClear) {
        queryClient.removeQueries({ queryKey: expectedKey, exact: true })
      }
      return overview
    }
    return applyWrittenPauseToOverview(overview, current)
  }
  if (allowClear && satisfied) {
    queryClient.removeQueries({ queryKey: expectedKey, exact: true })
  }
  return overview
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
  const queryKey = useMemo(
    () => ['sveltos', 'overview', base, ns, include, ...gatedKey] as const,
    [base, ns, include, gatedKey],
  )
  const drainRef = useRef<{ gen: number; controller: AbortController | null }>({
    gen: 0,
    controller: null,
  })

  useEffect(() => {
    return () => {
      drainRef.current.gen++
      drainRef.current.controller?.abort()
      drainRef.current.controller = null
    }
  }, [queryKey])

  const query = useQuery<SveltosOverview>({
    queryKey,
    queryFn: async ({ signal }) => {
      drainRef.current.gen++
      drainRef.current.controller?.abort()
      drainRef.current.controller = null
      const myGen = drainRef.current.gen

      const params = new URLSearchParams()
      if (ns) params.set('namespaces', ns)
      if (include) params.set('include', include)
      const expectedKey = sveltosOverviewExpectedWriteKey(base)
      const sentExpected = queryClient.getQueryData<SveltosExpectedProfileWrite>(expectedKey)
      appendExpectedWriteParams(params, sentExpected)
      const qs = params.toString()
      const firstPage = await guard(() => fetchJSON<SveltosOverview>(`/sveltos/overview${qs ? `?${qs}` : ''}`, signal))

      const needsProfDrain = Boolean(firstPage.profilesPage?.hasMore && firstPage.profilesPage.nextCursor)
      const needsRegDrain = Boolean(firstPage.registrationsPage?.hasMore && firstPage.registrationsPage.nextCursor)
      const authoritativeProfile = sentExpected
        ? (() => {
          const found = findExpectedProfile(firstPage.profiles, sentExpected)
          return found && (firstPage.expectedSatisfied || found.resourceVersion === sentExpected.resourceVersion) ? found : undefined
        })()
        : undefined

      const publishedFirst = reconcileExpectedWriteOnOverview(
        firstPage,
        expectedKey,
        sentExpected,
        queryClient,
        !needsProfDrain,
      )

      if ((needsProfDrain || needsRegDrain) && !signal?.aborted) {
        const controller = new AbortController()
        drainRef.current.controller = controller
        const drainSignal = controller.signal

        void (async () => {
          try {
            let currentOverview = publishedFirst

            const commit = (nextOverview: SveltosOverview, allowClear: boolean) => {
              if (drainRef.current.gen !== myGen || drainSignal.aborted) return
              const reconciled = reconcileExpectedWriteOnOverview(
                nextOverview,
                expectedKey,
                sentExpected,
                queryClient,
                allowClear,
              )
              currentOverview = reconciled
              queryClient.setQueryData<SveltosOverview>(queryKey, reconciled)
            }

            if (needsProfDrain && firstPage.profilesPage?.nextCursor) {
              let profiles = [...(firstPage.profiles ?? [])]
              let page: SveltosOverviewPage | undefined = firstPage.profilesPage
              let fetched = 1
              let resetRetried = false
              let expectedSatisfied = Boolean(firstPage.expectedSatisfied)
              let partial = Boolean(firstPage.partial)
              let bestAuthoritative = authoritativeProfile

              while (page?.hasMore && page.nextCursor && fetched < MAX_OVERVIEW_DRAIN_PAGES) {
                if (drainRef.current.gen !== myGen || drainSignal.aborted) return
                const nextParams = new URLSearchParams()
                if (ns) nextParams.set('namespaces', ns)
                nextParams.set('include', 'profiles')
                nextParams.set('cursor', page.nextCursor)
                appendExpectedWriteParams(nextParams, sentExpected)
                const nextData = await guard(() => fetchJSON<SveltosOverview>(`/sveltos/overview?${nextParams.toString()}`, drainSignal))
                if (drainRef.current.gen !== myGen || drainSignal.aborted) return
                fetched++
                partial = partial || Boolean(nextData.partial)
                if (nextData.expectedSatisfied) expectedSatisfied = true
                if (sentExpected) {
                  const freshAuth = findExpectedProfile(nextData.profiles, sentExpected)
                  if (freshAuth && (nextData.expectedSatisfied || freshAuth.resourceVersion === sentExpected.resourceVersion)) {
                    bestAuthoritative = freshAuth
                  }
                }
                if (nextData.profilesPage?.pageReset) {
                  profiles = preserveAuthoritativeProfile([...(nextData.profiles ?? [])], bestAuthoritative, sentExpected)
                  page = nextData.profilesPage
                  const profHasMore = Boolean(page?.hasMore)
                  const regHasMore = Boolean(currentOverview.registrationsPage?.hasMore)
                  commit({
                    ...currentOverview,
                    expectedSatisfied,
                    partial,
                    profiles,
                    profilesPage: page,
                    truncated: profHasMore || regHasMore,
                    registrationsTruncated: regHasMore,
                  }, !profHasMore)
                  if (resetRetried) break
                  resetRetried = true
                  continue
                }
                profiles = preserveAuthoritativeProfile(
                  mergeOverviewProfiles(profiles, nextData.profiles),
                  bestAuthoritative,
                  sentExpected,
                )
                page = nextData.profilesPage
                const profHasMore = Boolean(page?.hasMore)
                const regHasMore = Boolean(currentOverview.registrationsPage?.hasMore)
                commit({
                  ...currentOverview,
                  expectedSatisfied,
                  partial,
                  profiles,
                  profilesPage: page,
                  truncated: profHasMore || regHasMore,
                  registrationsTruncated: regHasMore,
                }, !profHasMore)
              }
              // Allow write-hint clearing once profile drain stops (even if capped by MAX_OVERVIEW_DRAIN_PAGES).
              if (currentOverview.profilesPage?.hasMore) {
                commit(currentOverview, true)
              }
            }

            if (needsRegDrain && firstPage.registrationsPage?.nextCursor) {
              const includeTokens = include.split(',').map(t => t.trim()).filter(Boolean)
              const regInclude = includeTokens.includes('destinations') ? 'registrations,destinations' : 'registrations'
              let registrations = [...(firstPage.registrations ?? [])]
              let page: SveltosOverviewPage | undefined = firstPage.registrationsPage
              let fetched = 1
              let resetRetried = false
              let partial = Boolean(currentOverview.partial)

              while (page?.hasMore && page.nextCursor && fetched < MAX_OVERVIEW_DRAIN_PAGES) {
                if (drainRef.current.gen !== myGen || drainSignal.aborted) return
                const nextParams = new URLSearchParams()
                if (ns) nextParams.set('namespaces', ns)
                nextParams.set('include', regInclude)
                nextParams.set('registrationsCursor', page.nextCursor)
                const nextData = await guard(() => fetchJSON<SveltosOverview>(`/sveltos/overview?${nextParams.toString()}`, drainSignal))
                if (drainRef.current.gen !== myGen || drainSignal.aborted) return
                fetched++
                partial = partial || Boolean(nextData.partial)
                if (nextData.registrationsPage?.pageReset) {
                  registrations = [...(nextData.registrations ?? [])]
                  page = nextData.registrationsPage
                  const profHasMore = Boolean(currentOverview.profilesPage?.hasMore)
                  const regHasMore = Boolean(page?.hasMore)
                  commit({
                    ...currentOverview,
                    partial,
                    registrations,
                    registrationsPage: page,
                    truncated: profHasMore || regHasMore,
                    registrationsTruncated: regHasMore,
                  }, true)
                  if (resetRetried) break
                  resetRetried = true
                  continue
                }
                registrations = mergeOverviewRegistrations(registrations, nextData.registrations)
                page = nextData.registrationsPage
                const profHasMore = Boolean(currentOverview.profilesPage?.hasMore)
                const regHasMore = Boolean(page?.hasMore)
                commit({
                  ...currentOverview,
                  partial,
                  registrations,
                  registrationsPage: page,
                  truncated: profHasMore || regHasMore,
                  registrationsTruncated: regHasMore,
                }, true)
              }
            }
          } catch {
            // Keep the usable already-published pages if background continuation aborts or fails.
          }
        })()
      }

      return publishedFirst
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

function cleanupRecordDedupKey(record: SveltosCleanupRecord): string {
  return record.summaryRef.uid || `${record.summaryRef.namespace ?? ''}/${record.summaryRef.name}`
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
  const resetStreakRef = useRef<{ scopeKey: string; count: number }>({ scopeKey, count: 0 })
  if (resetStreakRef.current.scopeKey !== scopeKey) {
    resetStreakRef.current = { scopeKey, count: 0 }
  }
  const [resetState, setResetState] = useState<{ scopeKey: string; count: number }>({ scopeKey, count: 0 })
  const consecutiveResets = resetState.scopeKey === scopeKey ? resetState.count : 0

  const [cleanupExtra, setCleanupExtra] = useState<{
    scopeKey: string
    items: SveltosCleanupRecord[]
    cursor?: string
    hasMore: boolean
    pageReset: boolean
    replaced: boolean
    loaded: boolean
    loading: boolean
  }>({ scopeKey, items: [], hasMore: false, pageReset: false, replaced: false, loaded: false, loading: false })

  const [removalExtra, setRemovalExtra] = useState<{
    scopeKey: string
    items: SveltosTargetDetail[]
    cursor?: string
    hasMore: boolean
    pageReset: boolean
    replaced: boolean
    loaded: boolean
    loading: boolean
  }>({ scopeKey, items: [], hasMore: false, pageReset: false, replaced: false, loaded: false, loading: false })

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
      ...gatedKey,
    ] as const,
    [base, kind, namespace, name, ns, targetApiKey, limit, trimmedQ, state, gatedKey],
  )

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
      const sentExpected = queryClient.getQueryData<SveltosExpectedProfileWrite>(expectedKey)
      if (sentExpected?.resourceVersion) {
        search.set('expectedResourceVersion', sentExpected.resourceVersion)
        if (sentExpected.uid) search.set('expectedUid', sentExpected.uid)
      }
      const qs = search.toString()
      const path = sveltosProfileApiPath(kind, namespace, name)
      let data = await guard(() => fetchJSON<SveltosProfileDetail>(`${path}${qs ? `?${qs}` : ''}`, signal))
      const current = queryClient.getQueryData<SveltosExpectedProfileWrite>(expectedKey)
      if (current) {
        if (
          (sentExpected && isSameExpectedWrite(current, sentExpected) && data.expectedSatisfied) ||
          (current.uid && data.uid && data.uid !== current.uid) ||
          data.resourceVersion === current.resourceVersion
        ) {
          queryClient.removeQueries({ queryKey: expectedKey, exact: true })
        } else {
          data = applyWrittenPauseToProfileDetail(data, current)
        }
      }
      if (pageParam && data.targets?.pageReset) {
        const nextCount = resetStreakRef.current.scopeKey === scopeKey ? resetStreakRef.current.count + 1 : 1
        resetStreakRef.current = { scopeKey, count: nextCount }
        setResetState({ scopeKey, count: nextCount })
      } else {
        resetStreakRef.current = { scopeKey, count: 0 }
        setResetState(prev => (prev.scopeKey === scopeKey && prev.count === 0 ? prev : { scopeKey, count: 0 }))
      }
      return data
    },
    getNextPageParam: (lastPage) => {
      if (resetStreakRef.current.scopeKey === scopeKey && resetStreakRef.current.count >= 2) {
        return undefined
      }
      return lastPage.targets?.hasMore && lastPage.targets.nextCursor ? lastPage.targets.nextCursor : undefined
    },
    select: (infinite) => {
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
        pageParams: [undefined, ...infinite.pageParams.slice(lastResetIdx + 1)],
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

  // Replace accumulated pages in the TanStack Query cache whenever a cursor page
  // returns pageReset: true so subsequent invalidations/polls refetch only 1 page.
  useEffect(() => {
    const cached = queryClient.getQueryData<InfiniteData<SveltosProfileDetail, string | undefined>>(queryKey)
    if (!cached || cached.pages.length <= 1) return
    let lastResetIdx = -1
    for (let i = cached.pages.length - 1; i >= 0; i--) {
      if (cached.pages[i]?.targets?.pageReset) {
        lastResetIdx = i
        break
      }
    }
    if (lastResetIdx <= 0) return
    queryClient.setQueryData<InfiniteData<SveltosProfileDetail, string | undefined>>(queryKey, {
      pages: cached.pages.slice(lastResetIdx),
      pageParams: [undefined, ...cached.pageParams.slice(lastResetIdx + 1)],
    })
  }, [queryClient, queryKey, query.dataUpdatedAt])

  const reloadPages = useCallback(() => {
    resetStreakRef.current = { scopeKey, count: 0 }
    setResetState({ scopeKey, count: 0 })
    setCleanupExtra({ scopeKey, items: [], hasMore: false, pageReset: false, replaced: false, loaded: false, loading: false })
    setRemovalExtra({ scopeKey, items: [], hasMore: false, pageReset: false, replaced: false, loaded: false, loading: false })
    void queryClient.resetQueries({ queryKey, exact: true })
  }, [queryClient, queryKey, scopeKey])

  const lastPage = query.data?.pages[query.data.pages.length - 1]
  const pageReset = Boolean(lastPage?.targets?.pageReset)
  const pageResetPaused = consecutiveResets >= 2

  const fetchNextPage: typeof query.fetchNextPage = useCallback(
    (...args) => {
      if (resetStreakRef.current.scopeKey === scopeKey && resetStreakRef.current.count >= 2) {
        return Promise.resolve({
          data: query.data,
          error: null,
          isError: false,
          isPending: false,
          isSuccess: true,
          status: 'success',
        } as unknown as Awaited<ReturnType<typeof query.fetchNextPage>>)
      }
      return query.fetchNextPage(...args)
    },
    [query, scopeKey],
  )

  const activeCleanupExtra = cleanupExtra.scopeKey === scopeKey ? cleanupExtra : null
  const cleanupItems = useMemo(() => {
    const baseItems = lastPage?.cleanup ?? []
    if (!activeCleanupExtra) return baseItems
    const source = activeCleanupExtra.replaced ? activeCleanupExtra.items : [...baseItems, ...activeCleanupExtra.items]
    const seen = new Set<string>()
    const merged: SveltosCleanupRecord[] = []
    for (const item of source) {
      const k = cleanupRecordDedupKey(item)
      if (seen.has(k)) continue
      seen.add(k)
      merged.push(item)
    }
    return merged
  }, [lastPage?.cleanup, activeCleanupExtra])
  const cleanupCursor = activeCleanupExtra?.loaded
    ? activeCleanupExtra.cursor
    : lastPage?.cleanupCursor
  const cleanupHasMore = Boolean(cleanupCursor)
  const cleanupPageReset = Boolean(activeCleanupExtra?.pageReset || lastPage?.cleanupPageReset)

  const loadMoreCleanup = useCallback(async () => {
    if (!cleanupCursor || activeCleanupExtra?.loading) return
    setCleanupExtra(prev => ({
      ...(prev.scopeKey === scopeKey ? prev : { scopeKey, items: [], hasMore: false, pageReset: false, replaced: false, loaded: false }),
      loading: true,
    }))
    try {
      const search = new URLSearchParams()
      if (ns) search.set('namespaces', ns)
      if (targetApiKey) search.set('target', targetApiKey)
      search.set('cleanupCursor', cleanupCursor)
      const path = sveltosProfileApiPath(kind, namespace, name)
      const next = await guard(() => fetchJSON<SveltosProfileDetail>(`${path}?${search.toString()}`))
      setCleanupExtra(prev => {
        const sameScope = prev.scopeKey === scopeKey
        const nextItems = next.cleanup ?? []
        if (next.cleanupPageReset) {
          return {
            scopeKey,
            items: nextItems,
            cursor: next.cleanupCursor,
            hasMore: Boolean(next.cleanupCursor),
            pageReset: true,
            replaced: true,
            loaded: true,
            loading: false,
          }
        }
        return {
          scopeKey,
          items: sameScope ? [...prev.items, ...nextItems] : nextItems,
          cursor: next.cleanupCursor,
          hasMore: Boolean(next.cleanupCursor),
          pageReset: false,
          replaced: sameScope ? prev.replaced : false,
          loaded: true,
          loading: false,
        }
      })
    } catch {
      setCleanupExtra(prev => ({ ...prev, loading: false }))
    }
  }, [cleanupCursor, activeCleanupExtra?.loading, scopeKey, ns, targetApiKey, kind, namespace, name, guard])

  const activeRemovalExtra = removalExtra.scopeKey === scopeKey ? removalExtra : null
  const removalPreviewItems = useMemo(() => {
    const baseItems = lastPage?.removalPreviews ?? []
    if (!activeRemovalExtra) return baseItems
    const source = activeRemovalExtra.replaced ? activeRemovalExtra.items : [...baseItems, ...activeRemovalExtra.items]
    const seen = new Set<string>()
    const merged: SveltosTargetDetail[] = []
    for (const item of source) {
      const k = sveltosClusterKey(item.ref)
      if (seen.has(k)) continue
      seen.add(k)
      merged.push(item)
    }
    return merged
  }, [lastPage?.removalPreviews, activeRemovalExtra])
  const removalPreviewsCursor = activeRemovalExtra?.loaded
    ? activeRemovalExtra.cursor
    : lastPage?.removalPreviewsCursor
  const removalPreviewsHasMore = Boolean(removalPreviewsCursor)
  const removalPreviewsPageReset = Boolean(activeRemovalExtra?.pageReset || lastPage?.removalPreviewsPageReset)

  const loadMoreRemovalPreviews = useCallback(async () => {
    if (!removalPreviewsCursor || activeRemovalExtra?.loading) return
    setRemovalExtra(prev => ({
      ...(prev.scopeKey === scopeKey ? prev : { scopeKey, items: [], hasMore: false, pageReset: false, replaced: false, loaded: false }),
      loading: true,
    }))
    try {
      const search = new URLSearchParams()
      if (ns) search.set('namespaces', ns)
      if (targetApiKey) search.set('target', targetApiKey)
      search.set('removalPreviewsCursor', removalPreviewsCursor)
      const path = sveltosProfileApiPath(kind, namespace, name)
      const next = await guard(() => fetchJSON<SveltosProfileDetail>(`${path}?${search.toString()}`))
      setRemovalExtra(prev => {
        const sameScope = prev.scopeKey === scopeKey
        const nextItems = next.removalPreviews ?? []
        if (next.removalPreviewsPageReset) {
          return {
            scopeKey,
            items: nextItems,
            cursor: next.removalPreviewsCursor,
            hasMore: Boolean(next.removalPreviewsCursor),
            pageReset: true,
            replaced: true,
            loaded: true,
            loading: false,
          }
        }
        return {
          scopeKey,
          items: sameScope ? [...prev.items, ...nextItems] : nextItems,
          cursor: next.removalPreviewsCursor,
          hasMore: Boolean(next.removalPreviewsCursor),
          pageReset: false,
          replaced: sameScope ? prev.replaced : false,
          loaded: true,
          loading: false,
        }
      })
    } catch {
      setRemovalExtra(prev => ({ ...prev, loading: false }))
    }
  }, [removalPreviewsCursor, activeRemovalExtra?.loading, scopeKey, ns, targetApiKey, kind, namespace, name, guard])

  return {
    ...query,
    fetchNextPage,
    hasNextPage: !pageResetPaused && query.hasNextPage,
    support,
    upgrade,
    pageReset,
    pageResetPaused,
    reloadPages,
    cleanupItems,
    cleanupHasMore,
    cleanupPageReset,
    loadingMoreCleanup: Boolean(activeCleanupExtra?.loading),
    loadMoreCleanup,
    removalPreviewItems,
    removalPreviewsHasMore,
    removalPreviewsPageReset,
    loadingMoreRemovalPreviews: Boolean(activeRemovalExtra?.loading),
    loadMoreRemovalPreviews,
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
